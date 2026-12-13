package definition

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
)

const spaceSystemDepartmentGrantsUpdatedEvent = "space.system_department_grants_updated"

func (s *Service) SpaceDepartmentGrants(ctx context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceDepartmentGrants, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceDepartmentGrants, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		return readSpaceDepartmentGrants(ctx, tx, actor.TenantID(), spaceID)
	})
}

func (s *Service) ReplaceSpaceDepartmentGrants(ctx context.Context, actor definitionbiz.Actor, spaceID string, input definitionbiz.SpaceDepartmentGrantsInput) (definitionbiz.SpaceDepartmentGrants, error) {
	proposed, err := normalizeSpaceDepartmentGrants(input)
	if err != nil {
		return definitionbiz.SpaceDepartmentGrants{}, err
	}
	for {
		result, err := s.replaceSpaceDepartmentGrants(ctx, actor, spaceID, proposed)
		if !errors.Is(err, errSpaceUserGroupLocksBusy) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return definitionbiz.SpaceDepartmentGrants{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func normalizeSpaceDepartmentGrants(input definitionbiz.SpaceDepartmentGrantsInput) (definitionbiz.SpaceDepartmentGrants, error) {
	if input.Revision < 0 {
		return definitionbiz.SpaceDepartmentGrants{}, invalid("invalid_space_department_grants", "请提供有效的空间部门授权修订号")
	}
	admins, adminErr := identitymodel.NormalizePermissionGroupDepartments(&input.AdminDepartmentIDs)
	members, memberErr := identitymodel.NormalizePermissionGroupDepartments(&input.MemberDepartmentIDs)
	if adminErr != nil || memberErr != nil {
		return definitionbiz.SpaceDepartmentGrants{}, invalid("invalid_space_department_grants", "管理员组和成员组各允许最多 1000 个有效且不重复的部门标识")
	}
	return definitionbiz.SpaceDepartmentGrants{Revision: input.Revision, AdminDepartmentIDs: admins, MemberDepartmentIDs: members}, nil
}

func readSpaceDepartmentGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (definitionbiz.SpaceDepartmentGrants, error) {
	result := definitionbiz.SpaceDepartmentGrants{AdminDepartmentIDs: []string{}, MemberDepartmentIDs: []string{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM space_department_grant_revisions
		WHERE (tenant_id,space_id)=($1,$2)),0)`, tenantID, spaceID).Scan(&result.Revision); err != nil || result.Revision == 0 {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT department_id, role FROM space_department_grants WHERE (tenant_id,space_id)=($1,$2)
		ORDER BY department_id COLLATE "C", role`, tenantID, spaceID)
	grants, err := querySpaceRows(rows, err, func(row scanner) (struct{ department, role string }, error) {
		var grant struct{ department, role string }
		err := row.Scan(&grant.department, &grant.role)
		return grant, err
	})
	if err != nil {
		return definitionbiz.SpaceDepartmentGrants{}, err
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

func (s *Service) replaceSpaceDepartmentGrants(ctx context.Context, actor definitionbiz.Actor, spaceID string, proposed definitionbiz.SpaceDepartmentGrants) (definitionbiz.SpaceDepartmentGrants, error) {
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceDepartmentGrants, error) {
		if _, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		tenantID := actor.TenantID()
		current, err := readSpaceDepartmentGrants(ctx, tx, tenantID, spaceID)
		if err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		if current.Revision != proposed.Revision {
			return definitionbiz.SpaceDepartmentGrants{}, staleSpaceDepartmentGrantRevision()
		}
		if slices.Equal(current.AdminDepartmentIDs, proposed.AdminDepartmentIDs) && slices.Equal(current.MemberDepartmentIDs, proposed.MemberDepartmentIDs) {
			return current, nil
		}
		added := append(newDepartmentIDs(proposed.AdminDepartmentIDs, current.AdminDepartmentIDs),
			newDepartmentIDs(proposed.MemberDepartmentIDs, current.MemberDepartmentIDs)...)
		slices.Sort(added)
		if err := validateActiveSpaceGrantDepartments(ctx, tx, tenantID, slices.Compact(added)); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		// An effective membership change can alter access through any local group.
		if _, err := lockSpaceUserGroups(ctx, tx, tenantID, spaceID, ""); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		proposed.Revision++
		if err := writeSpaceDepartmentGrants(ctx, tx, tenantID, spaceID, proposed); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		if err := requireAnyEffectiveSpaceAdmin(ctx, tx, tenantID, spaceID); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		if err := appendSpaceEvent(ctx, tx, actor, spaceID, spaceSystemDepartmentGrantsUpdatedEvent,
			eventResource{Type: "space_department_grants", ID: spaceID, Revision: proposed.Revision}, s.clock.Now().UTC(),
			map[string]any{"revision": proposed.Revision}, map[string]any{"revision": proposed.Revision, "before": current, "after": proposed}); err != nil {
			return definitionbiz.SpaceDepartmentGrants{}, err
		}
		return proposed, nil
	})
}

func newDepartmentIDs(desired, current []string) []string {
	var added []string
	for _, id := range desired {
		if _, exists := slices.BinarySearch(current, id); !exists {
			added = append(added, id)
		}
	}
	return added
}

func validateActiveSpaceGrantDepartments(ctx context.Context, tx *sql.Tx, tenantID string, departmentIDs []string) error {
	if len(departmentIDs) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_departments WHERE tenant_id = $1 AND id = ANY($2::text[]) AND active`,
		tenantID, departmentIDs).Scan(&count); err != nil {
		return err
	}
	if count != len(departmentIDs) {
		return invalid("invalid_space_department_grants", "新增的部门须为当前租户的启用部门")
	}
	return nil
}

func staleSpaceDepartmentGrantRevision() error {
	return conflict("stale_space_department_grant_revision", "空间部门授权已更新，请刷新后重试")
}

func writeSpaceDepartmentGrants(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, grants definitionbiz.SpaceDepartmentGrants) error {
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
