package notification

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func memberMetricDigestURL(notificationID string) string {
	return "/open/v1/me/notifications/" + notificationID + "/metric-digest"
}

// MemberMetricDigest evaluates each saved chart with the recipient's current
// access in one consistent read of the notification and chart data.
func (s *Service) MemberMetricDigest(ctx context.Context, actor authz.Subject, notificationID string) (notificationbiz.NotificationContent, error) {
	if !validInboxIdentifier.MatchString(notificationID) {
		return notificationbiz.NotificationContent{}, memberNotificationMissing()
	}
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	defer tx.Rollback()
	authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission)
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	var title string
	var raw []byte
	var scheduledFor time.Time
	err = authorization.Transaction().QueryRowContext(ctx, `SELECT rule_revision.name,rule_revision.actions->0,run.scheduled_for`+
		memberNotificationFrom+` WHERE `+visibility+`
		AND notification.id=$3 AND notification.kind='metric_digest'`,
		authorization.TenantID(), authorization.Subject().MemberID(), notificationID).Scan(&title, &raw, &scheduledFor)
	if errors.Is(err, sql.ErrNoRows) {
		return notificationbiz.NotificationContent{}, memberNotificationMissing()
	}
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	workItemTemplate, err := s.channels.workItemTemplate(ctx, tx, authorization.TenantID())
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	content, err := s.collaborators.Inbox.RenderMetricDigest(ctx, tx, actor, title, raw, scheduledFor, notificationmodel.MetricDigestBaseURL(workItemTemplate))
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	return content, tx.Commit()
}
