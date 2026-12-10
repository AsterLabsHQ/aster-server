package importexport

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/notificationkit"
	platformid "ones.local/backend/internal/platform/id"
)

// AppendCompletionNotificationTx records a member's completed import notification.
func AppendCompletionNotificationTx(ctx context.Context, tx *sql.Tx, writer notificationkit.Writer,
	header notificationkit.NotificationEvent, event eventkit.ProjectEvent,
) error {
	if event.Type != eventkit.RecordImportCompletedEvent {
		return nil
	}
	data, ok := event.Data.(importexportkit.Completion)
	if !ok || event.Resource.Type != "record_import" || !platformid.IsValidUUIDv7(event.Resource.ID) || data.ImportID != event.Resource.ID {
		return errors.New("invalid record import completion notification event")
	}
	if writer.AppendRecordImport == nil {
		return nil
	}
	return writer.AppendRecordImport(ctx, tx, notificationkit.RecordImportWrite{Event: header, ImportID: event.Resource.ID})
}
