package store

import (
	"context"
	"database/sql"
	"strings"

	"ones.local/backend/internal/authz"
)

const (
	memberNotificationAckPermission             = "member_notification.acknowledge"
	notificationChannelManagePermission         = "notification_channel.manage"
	projectNotificationChannelChoicesPermission = "notification_channel.list_choices"
)

func authorizeNotificationMember(ctx context.Context, tx *sql.Tx, actor Principal) (authz.Subject, error) {
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return authz.Subject{}, err
	}
	return actor.AuthorizationSubject()
}

// AuthorizeMemberNotificationTx reuses the legacy tenant-directory lock and live membership check.
func AuthorizeMemberNotificationTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, permissionID string) (authz.Context, error) {
	if subject.Kind() != authz.Member {
		return authz.Context{}, applicationOperationForbidden()
	}
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	if permissionID == memberNotificationAckPermission {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
			return authz.Context{}, err
		}
	}
	subject, err := authorizeNotificationMember(ctx, tx, actor)
	if err != nil {
		return authz.Context{}, err
	}
	return authz.NewTenantContext(tx, subject, actor.TenantID, permissionID)
}

func authorizeSpaceNotificationChannels(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, write bool) (authz.Context, error) {
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
			return authz.Context{}, err
		}
	}
	subject, err := authorizeNotificationMember(ctx, tx, actor)
	if err != nil {
		return authz.Context{}, err
	}
	if spaceID == "" || strings.TrimSpace(spaceID) != spaceID {
		return authz.Context{}, missing("space_not_found", "空间不存在或无法访问")
	}
	scope, err := authz.NewSpaceContext(tx, subject, actor.TenantID, spaceID, notificationChannelManagePermission)
	if err != nil {
		return authz.Context{}, err
	}
	if _, err := requireSpaceAdmin(ctx, scope.Transaction(), actor, scope.SpaceID(), write); err != nil {
		return authz.Context{}, err
	}
	return scope, nil
}
