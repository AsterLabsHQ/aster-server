package importexport

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/contracts/importexportcontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/kernel/events"
	platformid "ones.local/backend/internal/platform/id"
)

// AppendCompletionNotificationTx records a member's completed import notification.
func AppendCompletionNotificationTx(ctx context.Context, tx *sql.Tx, writer notificationcontract.Writer,
	header notificationcontract.NotificationEvent, event events.ProjectEvent,
) error {
	if event.Type != events.RecordImportCompletedEvent {
		return nil
	}
	data, ok := event.Data.(importexportcontract.Completion)
	if !ok || event.Resource.Type != "record_import" || !platformid.IsValidUUIDv7(event.Resource.ID) || data.ImportID != event.Resource.ID {
		return errors.New("invalid record import completion notification event")
	}
	if writer.AppendRecordImport == nil {
		return nil
	}
	return writer.AppendRecordImport(ctx, tx, notificationcontract.RecordImportWrite{Event: header, ImportID: event.Resource.ID})
}
