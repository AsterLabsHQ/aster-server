package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
)

const memberNotificationFilter = ` AND ($3::text='' OR notification_project.id=$3)
	AND ($4::text='' OR notification.kind=$4)`

// ValidMemberNotificationKind reports whether the inbox can filter on a kind.
func ValidMemberNotificationKind(kind string) bool {
	switch kind {
	case "space_access_review", "space_access_result", "automation_work_item", followerNotificationKind, commentMentionNotificationKind, metricDigestNotificationKind, reviewIssueNotificationKind, recordImportNotificationKind:
		return true
	default:
		return false
	}
}

func validateMemberNotificationFilter(projectID, kind string) error {
	if projectID != "" && !configIdentifier.MatchString(projectID) {
		return invalid("invalid_identifier", "请选择有效的项目")
	}
	if kind != "" && !ValidMemberNotificationKind(kind) {
		return invalid("invalid_notification_kind", "请选择有效的通知类型")
	}
	return nil
}

func (s *Store) CountUnreadMemberNotifications(ctx context.Context, actor Principal, projectID, kind string) (int64, error) {
	if actor.IsApplication() {
		return 0, applicationOperationForbidden()
	}
	if err := validateMemberNotificationFilter(projectID, kind); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	authorization, err := authorizeMemberNotification(ctx, tx, actor, memberNotificationReadPermission)
	if err != nil {
		return 0, err
	}
	count, err := countUnreadMemberNotifications(ctx, authorization, projectID, kind)
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

func countUnreadMemberNotifications(ctx context.Context, authorization authz.Context, projectID, kind string) (int64, error) {
	var count int64
	err := authorization.Transaction().QueryRowContext(ctx, `SELECT count(*)`+memberNotificationFrom+` WHERE `+memberNotificationVisibility+
		memberNotificationFilter+` AND notification.read_at IS NULL`,
		authorization.TenantID(), authorization.Subject().MemberID(), projectID, kind).Scan(&count)
	return count, err
}
