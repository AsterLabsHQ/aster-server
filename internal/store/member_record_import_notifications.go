package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/notificationkit"
)

type recordImportCompletedEventData struct {
	ImportID    string `json:"importId"`
	TypeID      string `json:"typeId"`
	Status      string `json:"status"`
	TotalRows   int    `json:"totalRows"`
	CreatedRows int    `json:"createdRows"`
	FailedRows  int    `json:"failedRows"`
	SkippedRows int    `json:"skippedRows"`
}

func appendRecordImportCompletedNotification(ctx context.Context, tx *sql.Tx, event eventEnvelope) error {
	if event.Type != recordImportCompletedEvent {
		return nil
	}
	data, ok := event.Data.(recordImportCompletedEventData)
	if !ok || event.Resource.Type != "record_import" || !ValidRecordImportID(event.Resource.ID) || data.ImportID != event.Resource.ID {
		return errors.New("invalid record import completion notification event")
	}

	writer := notificationWriterFrom(ctx).AppendRecordImport
	if writer == nil {
		return nil
	}
	return writer(ctx, tx, notificationkit.RecordImportWrite{Event: notificationEvent(event), ImportID: event.Resource.ID})
}
