-- One row per review-timeout nudge already delivered for an issue, reviewer,
-- and review status entry (issue.status_changed_at). The unique key makes the
-- nudge durable across scheduler ticks and concurrent workers, while leaving
-- the issue eligible again after it leaves and re-enters in_review or changes
-- reviewer.
CREATE TABLE IF NOT EXISTS review_timeout_nudge (
    workspace_id UUID NOT NULL,
    issue_id UUID NOT NULL,
    reviewer_id UUID NOT NULL,
    status_changed_at TIMESTAMPTZ NOT NULL,
    notified_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (issue_id, reviewer_id, status_changed_at)
);
