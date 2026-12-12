package definition

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/contracts/identitycontract"
)

type OrganizationDepartmentOption struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Name      string `json:"name"`
	ParentKey string `json:"parentKey,omitempty"`
}

func (s *Service) SpacePermissionGroups(ctx context.Context, actor Actor, spaceID string) ([]identitycontract.TenantPermissionGroupSummary, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]identitycontract.TenantPermissionGroupSummary, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		return listPermissionGroups(ctx, tx, actor.TenantID(), spaceID, true)
	})
}

func (s *Service) ProjectPermissionGroups(ctx context.Context, actor Actor, projectID string) ([]identitycontract.TenantPermissionGroupSummary, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]identitycontract.TenantPermissionGroupSummary, error) {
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

func (s *Service) SearchSpacePermissionGroupDepartments(ctx context.Context, actor Actor, spaceID, name string) ([]OrganizationDepartmentOption, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || !configText(name, 120) {
		return nil, invalid("invalid_organization_department_name", "部门名称须为 1 至 120 字")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]OrganizationDepartmentOption, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT department.id, department.department_key, department.name, COALESCE(parent.department_key, '')
			FROM tenant_departments department
			LEFT JOIN tenant_departments parent ON (parent.tenant_id, parent.id) = (department.tenant_id, department.parent_id)
			WHERE department.tenant_id = $1 AND department.active AND department.name COLLATE "C" = $2
			ORDER BY department.department_key COLLATE "C"`, actor.TenantID(), name)
		return querySpaceRows(rows, err, func(row scanner) (OrganizationDepartmentOption, error) {
			var option OrganizationDepartmentOption
			err := row.Scan(&option.ID, &option.Key, &option.Name, &option.ParentKey)
			return option, err
		})
	})
}
