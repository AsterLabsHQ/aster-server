package planning

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// ReviewBindingTx returns the binding created by the command, including the
// workflow revision at which the review node was defined.
func ReviewBindingTx(ctx context.Context, tx *sql.Tx, tenant, project, source, child string) (event.ReviewFacts, error) {
	var b event.ReviewFacts
	err := tx.QueryRowContext(ctx, `SELECT source_id::text,deliverable_id::text,source_workflow_id,source_node_id,source_config_revision,element_key
        FROM record_plan_generated_deliverables WHERE (tenant_id,project_id,source_id,deliverable_id)=($1,$2,$3,$4)`,
		tenant, project, source, child).Scan(&b.SourceID, &b.ChildID, &b.WorkflowID, &b.NodeID, &b.OriginRevision, &b.ElementKey)
	return b, err
}
