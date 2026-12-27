package review

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// ReviewBindingTx returns the binding created by the command, including the
// workflow revision at which the review node was defined.
func ReviewBindingTx(ctx context.Context, tx *sql.Tx, tenant, project, source, child string) (event.ReviewFacts, error) {
	var b event.ReviewFacts
	err := tx.QueryRowContext(ctx, `SELECT source_record_id::text,issue_record_id::text,source_workflow_id,source_node_id,source_flow_config_revision
        FROM record_review_issues WHERE (tenant_id,project_id,source_record_id,issue_record_id)=($1,$2,$3,$4)`,
		tenant, project, source, child).Scan(&b.SourceID, &b.ChildID, &b.WorkflowID, &b.NodeID, &b.OriginRevision)
	return b, err
}
