package importexport

import (
	"context"
	"database/sql"
	"errors"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

// AppendCompletionNotificationTx records a member's completed import notification.
func AppendCompletionNotificationTx(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer,
	header notificationmodel.NotificationEvent, event eventmodel.ProjectEvent,
) error {
	if event.Type != eventmodel.RecordImportCompletedEvent {
		return nil
	}
	data, ok := event.Data.(importexportmodel.Completion)
	if !ok || event.Resource.Type != "record_import" || !platformid.IsValidUUIDv7(event.Resource.ID) || data.ImportID != event.Resource.ID {
		return errors.New("invalid record import completion notification event")
	}
	if writer.AppendRecordImport == nil {
		return nil
	}
	return writer.AppendRecordImport(ctx, tx, notificationmodel.RecordImportWrite{Event: header, ImportID: event.Resource.ID})
}
