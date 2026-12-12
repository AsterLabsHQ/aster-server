package definition

import (
	"context"
	"database/sql"
	"strings"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/authzread"
)

// AuthorizeSpaceNotificationChannelsTx checks live effective space authority.
func AuthorizeSpaceNotificationChannelsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string, write bool) (authz.Context, error) {
	if subject.Kind() != authz.Member {
		return authz.Context{}, applicationOperationForbidden()
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, subject.TenantID(), false); err != nil {
			return authz.Context{}, err
		}
	}
	actor := Actor{Subject: subject}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return authz.Context{}, err
	}
	if spaceID == "" || strings.TrimSpace(spaceID) != spaceID {
		return authz.Context{}, missing("space_not_found", "空间不存在或无法访问")
	}
	scope, err := authz.NewSpaceContext(tx, subject, subject.TenantID(), spaceID, "notification_channel.manage")
	if err != nil {
		return authz.Context{}, err
	}
	if _, err := requireSpaceAdmin(ctx, scope.Transaction(), actor, scope.SpaceID(), write); err != nil {
		return authz.Context{}, err
	}
	return scope, nil
}

// AuthorizeProjectNotificationChannelsTx requires the direct project-admin grant.
func AuthorizeProjectNotificationChannelsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (authz.Context, error) {
	if err := requireTenantMember(ctx, tx, Actor{Subject: subject}); err != nil {
		return authz.Context{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, subject.TenantID(), projectID, "notification_channel.list_choices")
	if err != nil {
		return authz.Context{}, err
	}
	_, err = authzread.RequireConfigAdmin(ctx, scope.Transaction(), subject, scope.ProjectID(), false)
	return scope, err
}
