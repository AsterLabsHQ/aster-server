package planning

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/planningcontract"
)

type dependentNodeStartWriter struct{}

// NodeStartWriter exposes the transaction-bound dependent node enqueue command.
func NodeStartWriter() planningcontract.NodeStartWriter { return dependentNodeStartWriter{} }

// EnqueueDependentNodeStartsTx schedules eligible consumers after a committed
// candidate source change, keeping the jobs in the source mutation transaction.
// An empty nodeID represents a work-item status or workflow change.
func (dependentNodeStartWriter) EnqueueDependentNodeStartsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) error {
	_, err := tx.ExecContext(ctx, `SELECT enqueue_cross_project_node_start_jobs($1, $2, $3, $4)`,
		tenantID, projectID, recordID, nodeID)
	return err
}
