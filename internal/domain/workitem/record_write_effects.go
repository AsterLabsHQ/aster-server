package workitem

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/planningcontract"
)

// RecordWriteCollaborators are the date and node-start effects that share
// the work-item transaction.
type RecordWriteCollaborators struct {
	AutomationDates automationcontract.Writer
	NodeStarts      planningcontract.NodeStartWriter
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

func enqueueDependentNodeStarts(ctx context.Context, writer planningcontract.NodeStartWriter, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) error {
	if writer == nil {
		return errors.New("dependent node start writer not configured")
	}
	return writer.EnqueueDependentNodeStartsTx(ctx, tx, tenantID, projectID, recordID, nodeID)
}
