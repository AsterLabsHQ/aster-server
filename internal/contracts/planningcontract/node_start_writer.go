package planningcontract

import (
	"context"
	"database/sql"
)

// NodeStartWriter schedules dependent node starts on the source mutation transaction.
// An empty node ID identifies a work-item status or workflow change.
type NodeStartWriter interface {
	EnqueueDependentNodeStartsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) error
}
