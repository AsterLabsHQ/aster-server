package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"ones.local/backend/internal/notificationkit"
	"time"
)

const metricDigestNotificationKind = "metric_digest"

func memberMetricDigestURL(notificationID string) string {
	return "/open/v1/me/notifications/" + notificationID + "/metric-digest"
}

func enqueueMemberMetricDigest(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, runID string) (int, error) {
	ids, _, err := newMemberNotificationAddresses(len(rule.Action.MemberIDs), false)
	if err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `WITH target AS MATERIALIZED (
		SELECT input.member_id,input.notification_id
		FROM unnest($4::text[],$5::text[]) AS input(member_id,notification_id)
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=($1,$2,input.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		LEFT JOIN users u ON u.id=m.user_id
		WHERE m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active')
			AND project_scope_is_active(pm.tenant_id,pm.project_id)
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
		rule.TenantID, rule.ProjectID, runID, rule.Action.MemberIDs, ids)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	return int(count), err
}

// MemberMetricDigest evaluates each saved chart with the recipient's current
// access in one consistent read of the notification and chart data.
func (s *Store) MemberMetricDigest(ctx context.Context, actor Principal, notificationID string) (NotificationContent, error) {
	if !configIdentifier.MatchString(notificationID) {
		return NotificationContent{}, memberNotificationMissing()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return NotificationContent{}, err
	}
	defer tx.Rollback()
	authorization, err := authorizeMemberNotification(ctx, tx, actor, memberNotificationReadPermission)
	if err != nil {
		return NotificationContent{}, err
	}
	var title string
	var raw []byte
	var scheduledFor time.Time
	err = authorization.Transaction().QueryRowContext(ctx, `SELECT rule_revision.name,rule_revision.action,run.scheduled_for`+
		memberNotificationFrom+` WHERE `+memberNotificationVisibility+`
		AND notification.id=$3 AND notification.kind='metric_digest'`,
		authorization.TenantID(), authorization.Subject().MemberID(), notificationID).Scan(&title, &raw, &scheduledFor)
	if errors.Is(err, sql.ErrNoRows) {
		return NotificationContent{}, memberNotificationMissing()
	}
	if err != nil {
		return NotificationContent{}, err
	}
	var action AutomationAction
	if err := json.Unmarshal(raw, &action); err != nil {
		return NotificationContent{}, err
	}
	content, err := renderMemberMetricDigest(ctx, tx, s.regionalHolidays, actor, title, action.Charts, scheduledFor, notificationkit.MetricDigestBaseURL(s.notificationWorkItemURL))
	if err != nil {
		return NotificationContent{}, err
	}
	return content, tx.Commit()
}
