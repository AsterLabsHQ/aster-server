package workitem

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/planningkit"
)

// RecordWriteCollaborators are the date and node-start effects that share
// the work-item transaction.
type RecordWriteCollaborators struct {
	AutomationDates automationkit.Writer
	NodeStarts      planningkit.NodeStartWriter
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

func enqueueDependentNodeStarts(ctx context.Context, writer planningkit.NodeStartWriter, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) error {
	if writer == nil {
		return errors.New("dependent node start writer not configured")
	}
	return writer.EnqueueDependentNodeStartsTx(ctx, tx, tenantID, projectID, recordID, nodeID)
}
