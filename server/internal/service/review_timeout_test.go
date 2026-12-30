package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
)

type reviewTimeoutFixture struct {
	f          principalFixture
	svc        *ReviewTimeoutService
	issueID    string
	propertyID string
	reviewerID string
}

func newReviewTimeoutFixture(t *testing.T, timeoutHours float64, statusAge string) reviewTimeoutFixture {
	t.Helper()
	f, _ := newPrincipalFixture(t)
	reviewerID := f.member(t, "reviewer")
	propertyID := f.Insert(t, "issue_property", testutil.Cols{
		"workspace_id": f.WorkspaceID,
		"name":         "Reviewer " + fmt.Sprint(principalSeq.Add(1)),
		"type":         "actor",
		"description":  "",
		"config":       testutil.Raw("'{}'::jsonb"),
		"position":     1,
	})
	issueID := f.Issue(t, "Waiting for review", testutil.Cols{
		"status": "in_review",
		"properties": testutil.Raw(fmt.Sprintf(
			`'{"%s":"member:%s"}'::jsonb`, propertyID, reviewerID)),
	})
	if statusAge != "" {
		f.Exec(t, "UPDATE issue SET status_changed_at = now() - $2::interval WHERE id = $1", issueID, statusAge)
	}
	setReviewTimeoutSettings(t, f, timeoutHours, propertyID)
	f.Cleanup(t, "DELETE FROM review_timeout_nudge WHERE issue_id=$1", issueID)
	f.Cleanup(t, "DELETE FROM inbox_item WHERE issue_id=$1", issueID)
	return reviewTimeoutFixture{
		f:          f,
		svc:        &ReviewTimeoutService{Queries: f.q, TxStarter: f.Pool, Bus: events.New()},
		issueID:    issueID,
		propertyID: propertyID,
		reviewerID: reviewerID,
	}
}

func setReviewTimeoutSettings(t *testing.T, f principalFixture, timeoutHours float64, propertyID string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		WorkspaceSettingReviewTimeoutHours: timeoutHours,
		WorkspaceSettingReviewerPropertyID: propertyID,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.Exec(t, "UPDATE workspace SET settings = $2::jsonb WHERE id = $1", f.WorkspaceID, string(raw))
}

func (rf reviewTimeoutFixture) inboxCount(t *testing.T) int {
	return rf.f.Count(t, "SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND recipient_id=$2 AND type='review_requested'",
		rf.issueID, rf.reviewerID)
}

func (rf reviewTimeoutFixture) nudgeCount(t *testing.T) int {
	return rf.f.Count(t, "SELECT count(*) FROM review_timeout_nudge WHERE issue_id=$1", rf.issueID)
}

func TestReviewTimeoutSweepDisabledAndThreshold(t *testing.T) {
	rf := newReviewTimeoutFixture(t, 0, "3 hours")
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 0 {
		t.Fatalf("zero timeout delivered %d nudges", got)
	}
	if got := rf.nudgeCount(t); got != 0 {
		t.Fatalf("zero timeout recorded %d nudges", got)
	}

	setReviewTimeoutSettings(t, rf.f, 2, rf.propertyID)
	rf.f.Exec(t, "UPDATE issue SET status_changed_at = now() - interval '1 hour' WHERE id = $1", rf.issueID)
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 0 {
		t.Fatalf("below-threshold issue delivered %d nudges", got)
	}

	// Unrelated edits keep the continuous in_review clock running.
	var before string
	rf.f.QueryRow(t, "SELECT status_changed_at::text FROM issue WHERE id = $1", rf.issueID).Scan(&before)
	rf.f.Exec(t, "UPDATE issue SET title = 'Renamed', description = 'edited' WHERE id = $1", rf.issueID)
	var after string
	rf.f.QueryRow(t, "SELECT status_changed_at::text FROM issue WHERE id = $1", rf.issueID).Scan(&after)
	if before != after {
		t.Fatalf("unrelated edit changed status_changed_at: %q -> %q", before, after)
	}
	rf.f.Exec(t, "UPDATE issue SET status_changed_at = now() - interval '3 hours' WHERE id = $1", rf.issueID)
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 1 {
		t.Fatalf("due issue delivered %d nudges, want 1", got)
	}
	if got := rf.nudgeCount(t); got != 1 {
		t.Fatalf("due issue recorded %d nudges, want 1", got)
	}
}

func TestReviewTimeoutSweepOnceAcrossTicksAndWorkers(t *testing.T) {
	rf := newReviewTimeoutFixture(t, 2, "3 hours")
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := rf.svc.Sweep(context.Background())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := rf.inboxCount(t); got != 1 {
		t.Fatalf("concurrent sweeps delivered %d nudges, want 1", got)
	}
	if got := rf.nudgeCount(t); got != 1 {
		t.Fatalf("concurrent sweeps recorded %d nudges, want 1", got)
	}
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 1 {
		t.Fatalf("next tick delivered duplicate nudge, count %d", got)
	}
}

func TestReviewTimeoutSweepEligibleAgainAfterReenter(t *testing.T) {
	rf := newReviewTimeoutFixture(t, 2, "3 hours")
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 1 {
		t.Fatalf("first review entry delivered %d nudges", got)
	}
	rf.f.Exec(t, "UPDATE issue SET status = 'in_progress' WHERE id = $1", rf.issueID)
	rf.f.Exec(t, "UPDATE issue SET status = 'in_review' WHERE id = $1", rf.issueID)
	rf.f.Exec(t, "UPDATE issue SET status_changed_at = now() - interval '3 hours' WHERE id = $1", rf.issueID)
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 2 {
		t.Fatalf("second review entry delivered %d total nudges, want 2", got)
	}
	if got := rf.nudgeCount(t); got != 2 {
		t.Fatalf("second review entry recorded %d total nudges, want 2", got)
	}
}

func TestReviewTimeoutSweepSkipsMissingOrInaccessibleReviewer(t *testing.T) {
	t.Run("missing property value", func(t *testing.T) {
		rf := newReviewTimeoutFixture(t, 2, "3 hours")
		rf.f.Exec(t, "UPDATE issue SET properties = '{}'::jsonb WHERE id = $1", rf.issueID)
		if _, err := rf.svc.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := rf.inboxCount(t); got != 0 {
			t.Fatalf("missing reviewer delivered %d nudges", got)
		}
	})
	t.Run("non-member reviewer", func(t *testing.T) {
		rf := newReviewTimeoutFixture(t, 2, "3 hours")
		outsider := rf.f.User(t, "outsider", fmt.Sprintf("outsider-%d@multica.test", principalSeq.Add(1)))
		rf.f.Exec(t, "UPDATE issue SET properties = jsonb_build_object($2::text, $3::text) WHERE id = $1",
			rf.issueID, rf.propertyID, "member:"+outsider)
		if _, err := rf.svc.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := rf.f.Count(t, "SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND recipient_id=$2 AND type='review_requested'", rf.issueID, outsider); got != 0 {
			t.Fatalf("non-member reviewer received %d nudges", got)
		}
	})
	t.Run("private project access", func(t *testing.T) {
		rf := newReviewTimeoutFixture(t, 2, "3 hours")
		projectID := rf.f.Project(t, "Private review project", testutil.Cols{"visibility": "private"})
		rf.f.Exec(t, "UPDATE issue SET project_id = $2 WHERE id = $1", rf.issueID, projectID)
		if _, err := rf.svc.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := rf.inboxCount(t); got != 0 {
			t.Fatalf("reviewer outside private project received %d nudges", got)
		}
		rf.f.Exec(t, "INSERT INTO project_member (workspace_id, project_id, user_id) VALUES ($1, $2, $3)",
			rf.f.WorkspaceID, projectID, rf.reviewerID)
		rf.f.Cleanup(t, "DELETE FROM project_member WHERE project_id=$1 AND user_id=$2", projectID, rf.reviewerID)
		if _, err := rf.svc.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := rf.inboxCount(t); got != 1 {
			t.Fatalf("project member reviewer received %d nudges, want 1", got)
		}
	})
	t.Run("cross-workspace property", func(t *testing.T) {
		rf := newReviewTimeoutFixture(t, 2, "3 hours")
		other, _ := newPrincipalFixture(t)
		otherProperty := other.Insert(t, "issue_property", testutil.Cols{
			"workspace_id": other.WorkspaceID,
			"name":         "Foreign reviewer",
			"type":         "actor",
			"description":  "",
			"config":       testutil.Raw("'{}'::jsonb"),
			"position":     1,
		})
		setReviewTimeoutSettings(t, rf.f, 2, otherProperty)
		rf.f.Exec(t, "UPDATE issue SET properties = jsonb_build_object($2::text, $3::text) WHERE id = $1",
			rf.issueID, otherProperty, "member:"+rf.reviewerID)
		if _, err := rf.svc.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := rf.inboxCount(t); got != 0 {
			t.Fatalf("cross-workspace property delivered %d nudges", got)
		}
	})
}

func TestReviewTimeoutSweepRespectsMutedPreferences(t *testing.T) {
	rf := newReviewTimeoutFixture(t, 2, "3 hours")
	rf.f.Exec(t, `INSERT INTO notification_preference (workspace_id, user_id, preferences)
VALUES ($1, $2, '{"assignments":"muted"}'::jsonb)
ON CONFLICT (workspace_id, user_id) DO UPDATE SET preferences = EXCLUDED.preferences`,
		rf.f.WorkspaceID, rf.reviewerID)
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 0 {
		t.Fatalf("muted reviewer received %d nudges", got)
	}
	if got := rf.nudgeCount(t); got != 1 {
		t.Fatalf("muted reviewer claim count = %d, want 1", got)
	}
	rf.f.Exec(t, "UPDATE notification_preference SET preferences='{}'::jsonb WHERE workspace_id=$1 AND user_id=$2",
		rf.f.WorkspaceID, rf.reviewerID)
	if _, err := rf.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rf.inboxCount(t); got != 0 {
		t.Fatalf("unmuting delivered %d nudges for an already-handled status entry", got)
	}
}

func TestReviewTimeoutSweepSkipsMalformedStoredSettings(t *testing.T) {
	bad := newReviewTimeoutFixture(t, 2, "5 hours")
	due := newReviewTimeoutFixture(t, 2, "3 hours")
	for _, value := range []string{`"invalid"`, `1e400`} {
		bad.f.Exec(t, `UPDATE workspace SET settings = jsonb_set(settings,
			'{automation_review_timeout_hours}', $2::jsonb) WHERE id = $1`, bad.f.WorkspaceID, value)
		if _, err := due.svc.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if bad.nudgeCount(t) != 0 || due.inboxCount(t) != 1 {
			t.Fatalf("invalid timeout %s interfered with review reminders", value)
		}
	}
}
