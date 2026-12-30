-- name: ListReviewTimeoutCandidates :many
-- Bounded candidate scan for workspaces with the review timeout enabled.
-- Risky casts sit inside CASE branches so the planner cannot evaluate them on
-- malformed stored JSON, and member/project access filters keep ineligible
-- reviewers out of the batch so they cannot starve younger due issues.
WITH configured AS MATERIALIZED (
    SELECT i.id, i.workspace_id, i.status_changed_at, i.project_id,
           CASE
               WHEN jsonb_typeof(w.settings -> 'automation_review_timeout_hours') = 'number'
               THEN CASE
                   WHEN (w.settings ->> 'automation_review_timeout_hours')::numeric BETWEEN 0 AND 8760
                   THEN (w.settings ->> 'automation_review_timeout_hours')::numeric
               END
           END AS timeout_hours,
           CASE
               WHEN jsonb_typeof(w.settings -> 'automation_reviewer_property_id') = 'string'
               THEN CASE
                   WHEN lower(w.settings ->> 'automation_reviewer_property_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                   THEN lower(w.settings ->> 'automation_reviewer_property_id')
               END
           END AS property_id,
           CASE
               WHEN jsonb_typeof(i.properties -> lower(w.settings ->> 'automation_reviewer_property_id')) = 'string'
               THEN CASE
                   WHEN (i.properties ->> lower(w.settings ->> 'automation_reviewer_property_id')) ~
                        '^member:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
                   THEN substring((i.properties ->> lower(w.settings ->> 'automation_reviewer_property_id')) FROM 8)::uuid
               END
           END AS reviewer_id
    FROM issue i
    JOIN workspace w ON w.id = i.workspace_id
    WHERE i.status = 'in_review'
      AND w.settings -> 'automation_review_timeout_hours' IS NOT NULL
      AND w.settings ->> 'automation_reviewer_property_id' IS NOT NULL
)
SELECT c.id, c.workspace_id, c.status_changed_at
FROM configured c
JOIN issue_property p
  ON p.workspace_id = c.workspace_id
 AND p.id::text = c.property_id
 AND p.type = 'actor'
 AND p.archived_at IS NULL
JOIN member m
  ON m.workspace_id = c.workspace_id
 AND m.user_id = c.reviewer_id
 AND m.role IN ('owner', 'admin', 'member', 'guest')
LEFT JOIN project pr
  ON pr.id = c.project_id
 AND pr.workspace_id = c.workspace_id
WHERE c.timeout_hours > 0
  AND c.status_changed_at <= now() - (c.timeout_hours * interval '1 hour')
  AND (
      (m.role <> 'guest' AND (
          pr.id IS NULL OR pr.visibility <> 'private' OR EXISTS (
              SELECT 1 FROM project_member pm
              WHERE pm.workspace_id = c.workspace_id
                AND pm.project_id = c.project_id
                AND pm.user_id = c.reviewer_id
          )
      ))
      OR (m.role = 'guest' AND EXISTS (
          SELECT 1 FROM project_member pm
          WHERE pm.workspace_id = c.workspace_id
            AND pm.project_id = c.project_id
            AND pm.user_id = c.reviewer_id
      ))
  )
  AND NOT EXISTS (
      SELECT 1 FROM review_timeout_nudge n
      WHERE n.issue_id = c.id
        AND n.reviewer_id = c.reviewer_id
        AND n.status_changed_at = c.status_changed_at
  )
ORDER BY c.status_changed_at ASC, c.id ASC
LIMIT @row_limit;

-- name: LockIssueForReviewNudge :one
-- Rechecks the live issue under a share lock so a status change cannot land
-- between validation and the nudge insert.
SELECT id, workspace_id, title, status, status_changed_at, project_id, properties
FROM issue
WHERE id = $1 AND workspace_id = $2
FOR SHARE;

-- name: ClaimReviewTimeoutNudge :execrows
-- The durable dedupe claim for one (issue, reviewer, status entry). 0 rows
-- means another worker already claimed it.
INSERT INTO review_timeout_nudge (workspace_id, issue_id, reviewer_id, status_changed_at)
VALUES (@workspace_id, @issue_id, @reviewer_id, @status_changed_at)
ON CONFLICT (issue_id, reviewer_id, status_changed_at) DO NOTHING;
