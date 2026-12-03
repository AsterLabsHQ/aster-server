package store

import (
	"context"
	"database/sql"
	"strings"

	"ones.local/backend/internal/authz"
)

const (
	memberNotificationReadPermission            = "member_notification.read"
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

func authorizeMemberNotification(ctx context.Context, tx *sql.Tx, actor Principal, permissionID string) (authz.Context, error) {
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
