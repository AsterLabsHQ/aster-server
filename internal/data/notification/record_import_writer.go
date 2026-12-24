package notification

import (
	"context"
	"database/sql"
	"errors"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

const recordImportNotificationKind = "record_import_completed"

// AppendRecordImportNotificationTx appends a completed import notice for its eligible member operator.
func AppendRecordImportNotificationTx(ctx context.Context, tx *sql.Tx, input notificationmodel.RecordImportWrite) error {
	event := input.Event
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
		event.TenantID, event.ProjectID, input.ImportID).Scan(&recipientMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	notificationID, err := platformid.NewString()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH header AS (
		INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		SELECT $1, $2, $3, $4, $5, $5
		WHERE COALESCE((SELECT pref.record_import_enabled AND NOT ($6 = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			FROM member_notification_preferences pref WHERE (pref.tenant_id, pref.member_id) = ($1, $3)), true)
			AND NOT EXISTS (
			SELECT 1 FROM member_record_import_notifications prior
			WHERE (prior.tenant_id, prior.project_id, prior.import_id, prior.recipient_member_id) = ($1, $6, $7::uuid, $3)
		)
		RETURNING tenant_id, id, recipient_member_id, kind
	)
	INSERT INTO member_record_import_notifications (tenant_id, notification_id, recipient_member_id, kind, project_id, import_id, event_id)
	SELECT tenant_id, id, recipient_member_id, kind, $6, $7::uuid, $8 FROM header`,
		event.TenantID, notificationID, recipientMemberID, recordImportNotificationKind, event.OccurredAt,
		event.ProjectID, input.ImportID, event.ID)
	return err
}
