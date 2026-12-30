package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/issueproperty"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

const (
	reviewTimeoutSweepBatch = int32(100)
	reviewRequestedType     = "review_requested"
)

// ReviewTimeoutService nudges an issue's designated human reviewer once after
// the issue has stayed continuously in_review past its workspace timeout.
type ReviewTimeoutService struct {
	Queries   *db.Queries
	TxStarter TxStarter
	Bus       *events.Bus
}

// Sweep notifies eligible reviewers for one bounded batch of due issues. It
// returns how many notifications were written.
func (s *ReviewTimeoutService) Sweep(ctx context.Context) (int, error) {
	if s == nil || s.Queries == nil || s.TxStarter == nil {
		return 0, nil
	}
	candidates, err := s.Queries.ListReviewTimeoutCandidates(ctx, reviewTimeoutSweepBatch)
	if err != nil {
		return 0, fmt.Errorf("list review timeout candidates: %w", err)
	}
	nudged := 0
	var errs []error
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nudged, err
		}
		notified, err := s.processCandidate(ctx, candidate)
		if err != nil {
			slog.Warn("review timeout nudge: candidate failed",
				"workspace_id", util.UUIDToString(candidate.WorkspaceID),
				"issue_id", util.UUIDToString(candidate.ID),
				"error", err,
			)
			errs = append(errs, err)
			continue
		}
		if notified {
			nudged++
		}
	}
	return nudged, errors.Join(errs...)
}

func (s *ReviewTimeoutService) processCandidate(ctx context.Context, candidate db.ListReviewTimeoutCandidatesRow) (bool, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	settingsRaw, err := q.LockWorkspaceSettings(ctx, candidate.WorkspaceID)
	if err != nil {
		return false, err
	}
	settings := ParseWorkspaceAutomationSettings(settingsRaw)
	if settings.ReviewTimeoutHours == nil || settings.ReviewerPropertyID == "" {
		return false, nil
	}
	timeout := time.Duration(*settings.ReviewTimeoutHours * float64(time.Hour))
	if timeout <= 0 {
		return false, nil
	}

	issue, err := q.LockIssueForReviewNudge(ctx, db.LockIssueForReviewNudgeParams{
		ID:          candidate.ID,
		WorkspaceID: candidate.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if issue.Status != "in_review" || !issue.StatusChangedAt.Valid ||
		!issue.StatusChangedAt.Time.Equal(candidate.StatusChangedAt.Time) {
		return false, nil
	}
	var dbNow time.Time
	if err := tx.QueryRow(ctx, "SELECT now()").Scan(&dbNow); err != nil {
		return false, err
	}
	if dbNow.Sub(issue.StatusChangedAt.Time) < timeout {
		return false, nil
	}

	propertyID, err := util.ParseUUID(settings.ReviewerPropertyID)
	if err != nil {
		return false, nil
	}
	property, err := q.GetIssueProperty(ctx, db.GetIssuePropertyParams{
		ID:          propertyID,
		WorkspaceID: issue.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if property.ArchivedAt.Valid || property.Type != "actor" {
		return false, nil
	}

	var bag map[string]json.RawMessage
	if err := json.Unmarshal(issue.Properties, &bag); err != nil {
		return false, nil
	}
	rawReviewer, ok := bag[settings.ReviewerPropertyID]
	if !ok {
		return false, nil
	}
	refs, err := issueproperty.ActorRefsInValue(property.Type, rawReviewer)
	if err != nil || len(refs) != 1 || refs[0].Kind != "member" {
		return false, nil
	}
	reviewerID, err := util.ParseUUID(refs[0].ID)
	if err != nil {
		return false, nil
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID:      reviewerID,
		WorkspaceID: issue.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	hidden, err := projectaccess.ForMember(ctx, q, member)
	if err != nil {
		return false, err
	}
	if !hidden.CanSeeProject(issue.ProjectID) {
		return false, nil
	}

	claimed, err := q.ClaimReviewTimeoutNudge(ctx, db.ClaimReviewTimeoutNudgeParams{
		WorkspaceID:     issue.WorkspaceID,
		IssueID:         issue.ID,
		ReviewerID:      reviewerID,
		StatusChangedAt: issue.StatusChangedAt,
	})
	if err != nil {
		return false, err
	}
	if claimed == 0 {
		return false, nil
	}

	hours := strconv.FormatFloat(*settings.ReviewTimeoutHours, 'f', -1, 64)
	unit := "hours"
	if *settings.ReviewTimeoutHours == 1 {
		unit = "hour"
	}
	details, _ := json.Marshal(map[string]string{
		"reviewer_id":          util.UUIDToString(reviewerID),
		"review_timeout_hours": hours,
		"status_changed_at":    issue.StatusChangedAt.Time.UTC().Format(time.RFC3339),
	})
	var announce inbox.Deferred
	_, inserted, err := inbox.Deliver(ctx, q, &announce, inbox.Notification{
		Params: db.CreateInboxItemParams{
			ID:            dbid.NewV7(),
			WorkspaceID:   issue.WorkspaceID,
			RecipientType: "member",
			RecipientID:   reviewerID,
			Type:          reviewRequestedType,
			Severity:      "action_required",
			IssueID:       issue.ID,
			Title:         issue.Title,
			Body: pgtype.Text{
				String: fmt.Sprintf("This issue has been waiting for review for more than %s %s.", hours, unit),
				Valid:  true,
			},
			ActorType: pgtype.Text{String: "system", Valid: true},
			Details:   details,
		},
		IssueStatus: &issue.Status,
	})
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if inserted {
		announce.Flush(s.Bus)
	}
	return inserted, nil
}
