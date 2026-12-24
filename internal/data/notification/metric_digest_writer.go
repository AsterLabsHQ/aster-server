package notification

import (
	"context"
	"database/sql"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// EnqueueMemberMetricDigestTx creates member inbox receipts for a scheduled run.
func EnqueueMemberMetricDigestTx(ctx context.Context, tx *sql.Tx, input notificationmodel.MetricDigestInboxWrite) (int, error) {
	ids, _, err := newMemberNotificationAddresses(len(input.Recipients), false)
	if err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `WITH target AS MATERIALIZED (
		SELECT input.member_id,input.notification_id
		FROM unnest($4::text[],$5::text[]) AS input(member_id,notification_id)
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=($1,$2,input.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		LEFT JOIN users u ON u.id=m.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id,pref.member_id)=(pm.tenant_id,pm.member_id)
		WHERE m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active')
			AND project_scope_is_active(pm.tenant_id,pm.project_id)
			AND NOT ('metric_digest'=ANY(COALESCE(pref.muted_kinds,'{}'::text[])))
			AND NOT ($2=ANY(COALESCE(pref.muted_project_ids,'{}'::text[])))
			AND NOT EXISTS (SELECT 1 FROM member_metric_digest_notifications existing
				WHERE (existing.tenant_id,existing.project_id,existing.run_id,existing.recipient_member_id)=
					($1,$2,$3,input.member_id))
	), header AS (
		INSERT INTO member_notifications (tenant_id,id,recipient_member_id,kind,created_at,latest_at)
		SELECT $1,notification_id,member_id,'metric_digest',statement_timestamp(),statement_timestamp() FROM target
		RETURNING tenant_id,id,recipient_member_id,kind
	)
	INSERT INTO member_metric_digest_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,run_id)
	SELECT tenant_id,id,recipient_member_id,kind,$2,$3 FROM header`,
		input.TenantID, input.ProjectID, input.RunID, input.Recipients, ids)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	return int(count), err
}
