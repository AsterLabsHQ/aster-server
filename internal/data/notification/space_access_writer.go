package notification

import (
	"context"
	"database/sql"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

const accessNotificationHeaders = `WITH headers AS (
		INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		SELECT $1, recipient.notification_id, recipient.member_id, $4, $5, $5
		FROM unnest($6::text[], $7::text[]) AS recipient(member_id, notification_id)
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = ($1, recipient.member_id)
		WHERE `

// The caller holds the space or project lock until the request and notices commit together.
func appendSpaceAccessNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.SpaceAccessNotificationWrite) error {
	ids := make([]string, len(input.Recipients))
	for index := range ids {
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		ids[index] = id
	}
	if input.Kind == notificationmodel.ProjectAccessReviewNotification || input.Kind == notificationmodel.ProjectAccessResultNotification {
		return appendProjectAccessNotificationsTx(ctx, tx, input, ids)
	}
	_, err := tx.ExecContext(ctx, accessNotificationHeaders+`NOT ($4 = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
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

func appendProjectAccessNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.SpaceAccessNotificationWrite, ids []string) error {
	if input.Kind == notificationmodel.ProjectAccessResultNotification {
		if len(input.ProjectIDs) != 0 {
			_, err := tx.ExecContext(ctx, `UPDATE member_project_access_notifications SET status='closed'
				WHERE tenant_id=$1 AND project_id=ANY($2::text[]) AND status='pending'`, input.TenantID, input.ProjectIDs)
			return err
		}
		// Muting a result must still retire the reviewer's pending action.
		_, err := tx.ExecContext(ctx, `UPDATE member_project_access_notifications SET status=$5
			WHERE (tenant_id,project_id,request_id,applicant_member_id)=($1,$2,$3,$4) AND status='pending'`,
			input.TenantID, input.ProjectID, input.RequestID, input.ApplicantMemberID, input.Status)
		if err != nil || len(input.Recipients) == 0 {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, accessNotificationHeaders+`($4='project_access_review' OR (
			NOT ($4 = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT ($2 = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))))
			AND NOT EXISTS (SELECT 1 FROM member_project_access_notifications previous
				WHERE (previous.tenant_id, previous.project_id, previous.request_id, previous.recipient_member_id, previous.kind)
					= ($1, $2, $3, recipient.member_id, $4))
		RETURNING tenant_id, id, recipient_member_id, kind
	)
	INSERT INTO member_project_access_notifications
		(tenant_id, notification_id, project_id, request_id, recipient_member_id, kind, applicant_member_id, status)
	SELECT tenant_id, id, $2, $3, recipient_member_id, kind, $8, $9 FROM headers`,
		input.TenantID, input.ProjectID, input.RequestID, input.Kind, input.OccurredAt, input.Recipients, ids,
		input.ApplicantMemberID, input.Status)
	return err
}
