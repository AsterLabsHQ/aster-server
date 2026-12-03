package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
)

// A board or view addressed only by ID has no caller-supplied home. Its
// tenant lookup precedes the existing home and resource eligibility checks.
func metricTenantLookup(tx *sql.Tx, actor Principal, permissionID string) (authz.Context, error) {
	subject, err := recordAuthorizationSubject(actor)
	if err != nil {
		return authz.Context{}, err
	}
	return authz.NewTenantContext(tx, subject, actor.TenantID, permissionID)
}

func panoramaViewMissing() error {
	return missing("panorama_view_not_found", "全景视图不存在或无法访问")
}

func panoramaMemberReadScope(tx *sql.Tx, actor Principal) (authz.Context, error) {
	if actor.IsApplication() {
		return authz.Context{}, applicationOperationForbidden()
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return authz.Context{}, panoramaViewMissing()
	}
	return authz.NewTenantContext(tx, subject, actor.TenantID, "panorama_view.read")
}

func panoramaSpaceScope(tx *sql.Tx, actor Principal, spaceID, permissionID string) (authz.Context, error) {
	if actor.IsApplication() {
		return authz.Context{}, applicationOperationForbidden()
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return authz.Context{}, missing("space_not_found", "空间不存在或无法访问")
	}
	return authz.NewSpaceContext(tx, subject, actor.TenantID, spaceID, permissionID)
}

func panoramaSpaceAccess(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, permissionID string, lock bool) (Space, error) {
	authorization, err := panoramaSpaceScope(tx, actor, spaceID, permissionID)
	if err != nil {
		return Space{}, err
	}
	return spaceAccess(ctx, authorization.Transaction(), actor, authorization.SpaceID(), lock)
}
