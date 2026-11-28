package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

type SpaceDepartmentGrants struct {
	Revision            int64    `json:"revision"`
	AdminDepartmentIDs  []string `json:"adminDepartmentIds"`
	MemberDepartmentIDs []string `json:"memberDepartmentIds"`
}

type SpaceDepartmentGrantsInput SpaceDepartmentGrants

const spaceSystemDepartmentGrantsUpdatedEvent = "space.system_department_grants_updated"

func (s *Store) SpaceDepartmentGrants(ctx context.Context, actor Principal, spaceID string) (SpaceDepartmentGrants, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceDepartmentGrants{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	result, err := readSpaceDepartmentGrants(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceDepartmentGrants{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ReplaceSpaceDepartmentGrants(ctx context.Context, actor Principal, spaceID string, input SpaceDepartmentGrantsInput) (SpaceDepartmentGrants, error) {
	proposed, err := normalizeSpaceDepartmentGrants(input)
	if err != nil {
		return SpaceDepartmentGrants{}, err
	}
	for {
		result, err := s.replaceSpaceDepartmentGrants(ctx, actor, spaceID, proposed)
		if !errors.Is(err, errSpaceUserGroupLocksBusy) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return SpaceDepartmentGrants{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func normalizeSpaceDepartmentGrants(input SpaceDepartmentGrantsInput) (SpaceDepartmentGrants, error) {
	if input.Revision < 0 {
		return SpaceDepartmentGrants{}, invalid("invalid_space_department_grants", "请提供有效的空间部门授权修订号")
	}
	admins, adminErr := normalizePermissionGroupDepartments(&input.AdminDepartmentIDs)
	members, memberErr := normalizePermissionGroupDepartments(&input.MemberDepartmentIDs)
	if adminErr != nil || memberErr != nil {
		return SpaceDepartmentGrants{}, invalid("invalid_space_department_grants", "管理员组和成员组各允许最多 1000 个有效且不重复的部门标识")
	}
	return SpaceDepartmentGrants{Revision: input.Revision, AdminDepartmentIDs: admins, MemberDepartmentIDs: members}, nil
}

func readSpaceDepartmentGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (SpaceDepartmentGrants, error) {
	result := SpaceDepartmentGrants{AdminDepartmentIDs: []string{}, MemberDepartmentIDs: []string{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM space_department_grant_revisions
		WHERE (tenant_id,space_id)=($1,$2)),0)`, tenantID, spaceID).Scan(&result.Revision); err != nil || result.Revision == 0 {
		return result, err
	}
	grants, err := queryRows(ctx, tx, func(row scanner) (struct{ department, role string }, error) {
		var grant struct{ department, role string }
		err := row.Scan(&grant.department, &grant.role)
		return grant, err
	}, `SELECT department_id, role FROM space_department_grants WHERE (tenant_id,space_id)=($1,$2)
		ORDER BY department_id COLLATE "C", role`, tenantID, spaceID)
	if err != nil {
		return SpaceDepartmentGrants{}, err
	}
	for _, grant := range grants {
		if grant.role == "admin" {
			result.AdminDepartmentIDs = append(result.AdminDepartmentIDs, grant.department)
		} else {
			result.MemberDepartmentIDs = append(result.MemberDepartmentIDs, grant.department)
		}
	}
	return result, nil
}

func (s *Store) replaceSpaceDepartmentGrants(ctx context.Context, actor Principal, spaceID string, proposed SpaceDepartmentGrants) (SpaceDepartmentGrants, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceDepartmentGrants{}, err
	}
	defer tx.Rollback()
	if err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	current, err := readSpaceDepartmentGrants(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceDepartmentGrants{}, err
	}
	if current.Revision != proposed.Revision {
		return SpaceDepartmentGrants{}, staleSpaceDepartmentGrantRevision()
	}
	if slices.Equal(current.AdminDepartmentIDs, proposed.AdminDepartmentIDs) && slices.Equal(current.MemberDepartmentIDs, proposed.MemberDepartmentIDs) {
		return current, tx.Commit()
	}
	added := append(permissionGroupDifference(proposed.AdminDepartmentIDs, current.AdminDepartmentIDs),
		permissionGroupDifference(proposed.MemberDepartmentIDs, current.MemberDepartmentIDs)...)
	slices.Sort(added)
	if err := validateActivePermissionGroupDepartments(ctx, tx, actor.TenantID, slices.Compact(added)); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Code == "invalid_permission_group_departments" {
			return SpaceDepartmentGrants{}, invalid("invalid_space_department_grants", "新增的部门须为当前租户的启用部门")
		}
		return SpaceDepartmentGrants{}, err
	}
	// A change in space membership can change a project member's access through
	// any local group, regardless of the group's roster source.
	if _, err := lockSpaceUserGroups(ctx, tx, actor.TenantID, spaceID, ""); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	proposed.Revision++
	if err := writeSpaceDepartmentGrants(ctx, tx, actor.TenantID, spaceID, proposed); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	if err := requireAnyEffectiveSpaceAdmin(ctx, tx, actor.TenantID, spaceID); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, spaceSystemDepartmentGrantsUpdatedEvent,
		eventResource{Type: "space_department_grants", ID: spaceID, Revision: proposed.Revision}, nil, time.Now().UTC(),
		map[string]any{"revision": proposed.Revision}, map[string]any{"revision": proposed.Revision, "before": current, "after": proposed}); err != nil {
		return SpaceDepartmentGrants{}, err
	}
	return proposed, tx.Commit()
}

func staleSpaceDepartmentGrantRevision() error {
	return conflict("stale_space_department_grant_revision", "空间部门授权已更新，请刷新后重试")
}

func writeSpaceDepartmentGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, grants SpaceDepartmentGrants) error {
	head, err := tx.ExecContext(ctx, `INSERT INTO space_department_grant_revisions (tenant_id, space_id, revision) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id,space_id) DO UPDATE SET revision=EXCLUDED.revision
		WHERE space_department_grant_revisions.revision=EXCLUDED.revision-1`, tenantID, spaceID, grants.Revision)
	if err != nil {
		return err
	}
	count, err := head.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return staleSpaceDepartmentGrantRevision()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_department_grants WHERE (tenant_id,space_id)=($1,$2)
		AND ((role='admin' AND department_id <> ALL(COALESCE($3::text[],ARRAY[]::text[])))
			OR (role='member' AND department_id <> ALL(COALESCE($4::text[],ARRAY[]::text[]))))`,
		tenantID, spaceID, grants.AdminDepartmentIDs, grants.MemberDepartmentIDs); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_department_grants (tenant_id,space_id,department_id,role)
		SELECT $1,$2,department_id,role FROM (
			SELECT unnest($3::text[]) AS department_id, 'admin' AS role
			UNION ALL SELECT unnest($4::text[]), 'member'
		) desired ON CONFLICT (tenant_id,space_id,department_id,role) DO NOTHING`,
		tenantID, spaceID, grants.AdminDepartmentIDs, grants.MemberDepartmentIDs)
	return err
}
