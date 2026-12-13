package definition

import (
	"context"
	"database/sql"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
)

// AuthorizeSpaceNotificationChannelsTx checks live effective space authority.
func AuthorizeSpaceNotificationChannelsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string, write bool) (authz.Context[sql.Tx], error) {
	if subject.Kind() != authz.Member {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, subject.TenantID(), false); err != nil {
			return authz.Context[sql.Tx]{}, err
		}
	}
	actor := definitionbiz.Actor{Subject: subject}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	if spaceID == "" || strings.TrimSpace(spaceID) != spaceID {
		return authz.Context[sql.Tx]{}, missing("space_not_found", "空间不存在或无法访问")
	}
	scope, err := authz.NewSpaceContext(tx, subject, subject.TenantID(), spaceID, "notification_channel.manage")
	if err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	if _, err := requireSpaceAdmin(ctx, scope.Transaction(), actor, scope.SpaceID(), write); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	return scope, nil
}

// AuthorizeProjectNotificationChannelsTx requires the direct project-admin grant.
func AuthorizeProjectNotificationChannelsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (authz.Context[sql.Tx], error) {
	if err := requireTenantMember(ctx, tx, definitionbiz.Actor{Subject: subject}); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, subject.TenantID(), projectID, "notification_channel.list_choices")
	if err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	_, err = authzread.RequireConfigAdmin(ctx, scope.Transaction(), subject, scope.ProjectID(), false)
	return scope, err
}
