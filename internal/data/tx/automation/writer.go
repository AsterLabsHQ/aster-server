package automation

import (
	"context"
	"database/sql"
)

// Writer updates automation date projections on the source mutation transaction.
type Writer interface {
	InsertRecordDatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs ...string) error
	RefreshRecordDatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs ...string) error
	RefreshPlanNodeDatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) error
}
