package workitem

import (
	"context"
	"database/sql"
	"errors"

	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// RecordWriteCollaborators are the date and node-start effects that share
// the work-item transaction.
type RecordWriteCollaborators struct {
	AutomationDates automationtx.Writer
	NodeStarts      planningtx.NodeStartWriter
}

var errAutomationDatesRequired = errors.New("automation record date writer not configured")

func (w RecordWriteCollaborators) refreshRecordEffects(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, statusChanged, datesChanged bool) error {
	if statusChanged {
		if err := enqueueDependentNodeStarts(ctx, w.NodeStarts, tx, tenantID, projectID, recordID, ""); err != nil {
			return err
		}
	}
	if datesChanged {
		if w.AutomationDates == nil {
			return errAutomationDatesRequired
		}
		return w.AutomationDates.RefreshRecordDatesTx(ctx, tx, tenantID, projectID, recordID)
	}
	return nil
}

func enqueueDependentNodeStarts(ctx context.Context, writer planningtx.NodeStartWriter, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) error {
	if writer == nil {
		return errors.New("dependent node start writer not configured")
	}
	return writer.EnqueueDependentNodeStartsTx(ctx, tx, tenantID, projectID, recordID, nodeID)
}
