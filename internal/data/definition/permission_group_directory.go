package definition

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
)

func (s *Service) SpacePermissionGroups(ctx context.Context, actor definitionbiz.Actor, spaceID string) ([]identitymodel.TenantPermissionGroupSummary, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]identitymodel.TenantPermissionGroupSummary, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		return listPermissionGroups(ctx, tx, actor.TenantID(), spaceID, true)
	})
}

func (s *Service) ProjectPermissionGroups(ctx context.Context, actor definitionbiz.Actor, projectID string) ([]identitymodel.TenantPermissionGroupSummary, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]identitymodel.TenantPermissionGroupSummary, error) {
		if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
			return nil, err
		}
		var spaceID string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID(), projectID).Scan(&spaceID); err != nil {
			return nil, err
		}
		return listPermissionGroups(ctx, tx, actor.TenantID(), spaceID, true)
	})
}

func (s *Service) SearchSpacePermissionGroupDepartments(ctx context.Context, actor definitionbiz.Actor, spaceID string, query definitionbiz.OrganizationDepartmentQuery) ([]definitionbiz.OrganizationDepartmentOption, error) {
	name := strings.TrimSpace(query.Name)
	if !utf8.ValidString(name) || !configText(name, 120) {
		return nil, invalid("invalid_organization_department_name", "部门名称须为 1 至 120 字")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.OrganizationDepartmentOption, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT department.id, department.department_key, department.name, COALESCE(parent.department_key, '')
			FROM tenant_departments department
			LEFT JOIN tenant_departments parent ON (parent.tenant_id, parent.id) = (department.tenant_id, department.parent_id)
			WHERE department.tenant_id = $1 AND department.active
				AND CASE WHEN $3 THEN strpos(lower(department.name), lower($2)) > 0 ELSE department.name COLLATE "C" = $2 END
			ORDER BY department.department_key COLLATE "C" LIMIT CASE WHEN $3 THEN 50 END`, actor.TenantID(), name, query.Partial)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.OrganizationDepartmentOption, error) {
			var option definitionbiz.OrganizationDepartmentOption
			err := row.Scan(&option.ID, &option.Key, &option.Name, &option.ParentKey)
			return option, err
		})
	})
}
