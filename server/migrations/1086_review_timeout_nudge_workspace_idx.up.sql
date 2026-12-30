CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_review_timeout_nudge_workspace
    ON review_timeout_nudge (workspace_id);
