package notification

import (
	"context"
	"database/sql"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// The caller holds the space lock from the request or decision for the whole transaction.
func appendSpaceAccessNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.SpaceAccessNotificationWrite) error {
	ids := make([]string, len(input.Recipients))
	for index := range ids {
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		ids[index] = id
	}
	// Approval requests needing the recipient's decision always bypass preferences.
	_, err := tx.ExecContext(ctx, `WITH headers AS (
		INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		SELECT $1, recipient.notification_id, recipient.member_id, $4, $5, $5
		FROM unnest($6::text[], $7::text[]) AS recipient(member_id, notification_id)
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = ($1, recipient.member_id)
		WHERE ($4 = 'space_access_review' OR COALESCE(pref.space_access_enabled, true))
			AND NOT EXISTS (SELECT 1 FROM member_space_access_notifications previous
			WHERE (previous.tenant_id, previous.space_id, previous.request_id, previous.recipient_member_id, previous.kind)
				= ($1, $2, $3, recipient.member_id, $4))
		RETURNING tenant_id, id, recipient_member_id, kind
	)
	INSERT INTO member_space_access_notifications (tenant_id, notification_id, space_id, request_id, recipient_member_id, kind)
	SELECT tenant_id, id, $2, $3, recipient_member_id, kind FROM headers`,
		input.TenantID, input.SpaceID, input.RequestID, input.Kind, input.OccurredAt, input.Recipients, ids)
	return err
}
