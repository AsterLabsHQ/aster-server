package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

const recordImportNotificationKind = "record_import_completed"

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

	var recipientMemberID string
	err := tx.QueryRowContext(ctx, `SELECT s.actor_member_id
		FROM record_import_sessions s
		JOIN project_members recipient
			ON (recipient.tenant_id, recipient.project_id, recipient.member_id) = (s.tenant_id, s.project_id, s.actor_member_id)
		JOIN tenant_members member
			ON (member.tenant_id, member.id) = (recipient.tenant_id, recipient.member_id)
		LEFT JOIN users account ON account.id = member.user_id
		WHERE (s.tenant_id, s.project_id, s.id) = ($1, $2, $3::uuid)
			AND s.actor_member_id IS NOT NULL
			AND member.disabled_at IS NULL
			AND (member.user_id IS NULL OR account.status = 'active')
			AND project_scope_is_active(s.tenant_id, s.project_id)`,
		event.TenantID, event.ProjectID, event.Resource.ID).Scan(&recipientMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	notificationID, err := newSystemID()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH header AS (
		INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		SELECT $1, $2, $3, $4, $5, $5
		WHERE NOT EXISTS (
			SELECT 1 FROM member_record_import_notifications prior
			WHERE (prior.tenant_id, prior.project_id, prior.import_id, prior.recipient_member_id) = ($1, $6, $7::uuid, $3)
		)
		RETURNING tenant_id, id, recipient_member_id, kind
	)
	INSERT INTO member_record_import_notifications (tenant_id, notification_id, recipient_member_id, kind, project_id, import_id, event_id)
	SELECT tenant_id, id, recipient_member_id, kind, $6, $7::uuid, $8 FROM header`,
		event.TenantID, notificationID, recipientMemberID, recordImportNotificationKind, event.OccurredAt,
		event.ProjectID, event.Resource.ID, event.EventID)
	return err
}

func recordImportNotificationContent(projectID, importID, status, fileName string, totalRows, createdRows, failedRows, skippedRows int) *NotificationContent {
	title := "工作项批量导入完成"
	switch status {
	case RecordImportStatusPartiallySucceeded:
		title = "工作项批量导入部分成功"
	case RecordImportStatusFailed:
		title = "工作项批量导入失败"
	case RecordImportStatusCanceled:
		title = "工作项批量导入已取消"
	}
	content := &NotificationContent{
		Title: title,
		Fields: []NotificationContentField{
			{Label: "总行数", Value: strconv.Itoa(totalRows)},
			{Label: "已创建", Value: strconv.Itoa(createdRows)},
			{Label: "失败", Value: strconv.Itoa(failedRows)},
			{Label: "跳过", Value: strconv.Itoa(skippedRows)},
		},
	}
	if fileName != "" {
		content.Paragraphs = []string{fileName}
	}
	if failedRows+skippedRows > 0 && projectID != "" && importID != "" {
		content.ErrorReportURL = fmt.Sprintf("/open/v1/projects/%s/record-imports/%s/errors", projectID, importID)
	}
	return content
}
