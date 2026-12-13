package notification

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const memberNotificationFilter = ` AND ($3::text='' OR notification_project.id=$3)
	AND ($4::text='' OR notification.kind=$4)`

func validateMemberNotificationFilter(projectID, kind string) error {
	if projectID != "" && !validInboxIdentifier.MatchString(projectID) {
		return errs.Invalid("invalid_identifier", "请选择有效的项目")
	}
	if kind != "" && !notificationbiz.ValidMemberNotificationKind(kind) {
		return errs.Invalid("invalid_notification_kind", "请选择有效的通知类型")
	}
	return nil
}

func (s *Service) CountUnreadMemberNotifications(ctx context.Context, actor authz.Subject, projectID, kind string) (int64, error) {
	if actor.Kind() != authz.Member {
		return 0, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if err := validateMemberNotificationFilter(projectID, kind); err != nil {
		return 0, err
	}
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission)
	if err != nil {
		return 0, err
	}
	count, err := countUnreadMemberNotifications(ctx, authorization, projectID, kind)
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

func countUnreadMemberNotifications(ctx context.Context, authorization authz.Context[sql.Tx], projectID, kind string) (int64, error) {
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	var count int64
	err := authorization.Transaction().QueryRowContext(ctx, `SELECT count(*)`+memberNotificationFrom+` WHERE `+visibility+
		memberNotificationFilter+` AND notification.read_at IS NULL`,
		authorization.TenantID(), authorization.Subject().MemberID(), projectID, kind).Scan(&count)
	return count, err
}
