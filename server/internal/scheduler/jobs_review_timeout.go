package scheduler

import (
	"context"
	"time"
)

// JobNameReviewTimeoutSweep is the canonical name used in audit rows.
// Stable across releases — do not rename without a migration.
const JobNameReviewTimeoutSweep = "review_timeout_sweep"

// ReviewTimeoutSweepJob nudges reviewers of issues that have stayed in_review
// past their workspace's configured timeout. Due issues wait in the issue
// state, so a missed bucket only delays the nudge to the next one. One replica
// runs each bucket; the durable claim row still deduplicates concurrent
// workers. run returns how many notifications it delivered.
func ReviewTimeoutSweepJob(run func(ctx context.Context) (int, error)) JobSpec {
	return JobSpec{
		Name:              JobNameReviewTimeoutSweep,
		Cadence:           5 * time.Minute,
		CatchUpMode:       CatchUpLatestOnly,
		CatchUpWindow:     time.Hour,
		RunTimeout:        2 * time.Minute,
		StaleTimeout:      4 * time.Minute,
		HeartbeatInterval: 30 * time.Second,
		AllowStaleReentry: true,
		MaxAttempts:       1,
		Scopes:            StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, _ HandlerInput) (HandlerResult, error) {
			nudged, err := run(ctx)
			return HandlerResult{RowsAffected: int64(nudged)}, err
		},
	}
}
