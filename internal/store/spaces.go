package store

import (
	"context"
	"database/sql"
	"errors"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit"
)

type Space = definitionkit.Space

func scanSpace(row scanner) (Space, error) {
	var space Space
	err := row.Scan(&space.ID, &space.Name, &space.Role, &space.IconKey, &space.LifecycleRevision)
	return space, err
}

func spaceAccess(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, write bool) (Space, error) {
	if actor.IsApplication() {
		return Space{}, applicationOperationForbidden()
	}
	if write {
		var locked string
		err := tx.QueryRowContext(ctx, `SELECT s.id FROM spaces s WHERE (s.tenant_id,s.id)=($1,$2) AND s.deleted_at IS NULL
			AND EXISTS (SELECT 1 FROM space_effective_members m WHERE (m.tenant_id,m.space_id,m.member_id)=(s.tenant_id,s.id,$3))
			FOR UPDATE OF s`, actor.TenantID, spaceID, actor.MemberID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return Space{}, missing("space_not_found", "空间不存在或无法访问")
		}
		if err != nil {
			return Space{}, err
		}
	}
	// A writer may have waited behind a role or organization change. Resolve
	// its effective role in a fresh statement while holding the space lock.
	space, err := scanSpace(tx.QueryRowContext(ctx, `SELECT s.id, s.name, m.role, s.icon_key, s.lifecycle_revision
		FROM active_spaces s JOIN space_effective_members m ON (m.tenant_id,m.space_id)=(s.tenant_id,s.id)
		WHERE (s.tenant_id,s.id,m.member_id)=($1,$2,$3)`, actor.TenantID, spaceID, actor.MemberID))
	if errors.Is(err, sql.ErrNoRows) {
		return Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	return space, err
}

func requireSpaceAdmin(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, write bool) (Space, error) {
	return requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "space.manage", write)
}

func requireScopedSpaceAdmin(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, permissionID string, write bool) (Space, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		if actor.IsApplication() {
			return Space{}, invalidApplicationToken()
		}
		return Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	if !configIdentifier.MatchString(spaceID) {
		return Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	scope, err := authz.NewSpaceContext(tx, subject, actor.TenantID, spaceID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return Space{}, applicationOperationForbidden()
	}
	if err != nil {
		return Space{}, err
	}
	space, err := spaceAccess(ctx, scope.Transaction(), actor, scope.SpaceID(), write)
	if err != nil {
		return Space{}, err
	}
	if space.Role != "admin" {
		return Space{}, &Error{Code: "space_admin_required", Message: "需要空间管理员权限", Status: 403}
	}
	return space, nil
}

// Cross-space commands lock in ID order even when the source and target are reversed.
func requireSpaceAdminPair(ctx context.Context, tx *sql.Tx, actor Principal, sourceID, targetID string, write bool) (Space, error) {
	if write && targetID < sourceID {
		target, err := requireSpaceAdmin(ctx, tx, actor, targetID, true)
		if err != nil {
			return Space{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, sourceID, true); err != nil {
			return Space{}, err
		}
		return target, nil
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, sourceID, write); err != nil {
		return Space{}, err
	}
	return requireSpaceAdmin(ctx, tx, actor, targetID, write)
}

func lockSpacePair(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string, activeOnly bool) error {
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM spaces WHERE tenant_id = $1 AND id IN ($2, $3) AND (NOT $4::boolean OR deleted_at IS NULL)
		ORDER BY id COLLATE "C" FOR UPDATE`, tenantID, sourceID, targetID, activeOnly)
	if err != nil {
		return err
	}
	if len(ids) != 2 {
		return missing("space_not_found", "空间不存在或无法访问")
	}
	return nil
}
