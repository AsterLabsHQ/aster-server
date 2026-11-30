package store

import (
	"context"
	"database/sql"
)

// A new source release can resolve a reuse issue. A local publication can
// also clear a draft blocker or a stopped sync targeting that project.
// Worker publications wake outgoing links only. The ordered selection
// serializes overlapping source and target updates to the same reuse rows.
func wakeWorkItemTypeReusesAfterPublication(ctx context.Context, tx *sql.Tx, tenantID, projectID, templateID string,
	includeIncoming bool) error {
	_, err := tx.ExecContext(ctx, `WITH candidates AS (
		SELECT target_project_id, id FROM work_item_type_reuses
		WHERE tenant_id=$1 AND state IN ('active','blocked')
		AND (next_attempt_at IS NULL OR next_attempt_at>statement_timestamp())
		AND (source_project_id=$2 OR source_template_id=$3
			OR ($4 AND target_project_id=$2 AND (next_attempt_at IS NULL OR last_issue_code='work_item_type_reuse_local_draft')))
		ORDER BY target_project_id COLLATE "C", id FOR UPDATE
	)
	UPDATE work_item_type_reuses AS reuse
	SET next_attempt_at=statement_timestamp(),
		consecutive_failures=CASE WHEN reuse.next_attempt_at IS NULL THEN 0 ELSE reuse.consecutive_failures END,
		updated_at=CASE WHEN reuse.next_attempt_at IS NULL THEN statement_timestamp() ELSE reuse.updated_at END
	FROM candidates
	WHERE (reuse.tenant_id, reuse.target_project_id, reuse.id)=($1, candidates.target_project_id, candidates.id)`,
		tenantID, projectID, templateID, includeIncoming)
	return err
}
