package store

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"
)

type OrganizationDepartmentOption struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Name      string `json:"name"`
	ParentKey string `json:"parentKey,omitempty"`
}

func (s *Store) SearchSpacePermissionGroupDepartments(ctx context.Context, actor Principal, spaceID, name string) ([]OrganizationDepartmentOption, error) {
	name = strings.TrimSpace(name)
	if !validOrganizationDepartmentName(name) {
		return nil, invalid("invalid_organization_department_name", "部门名称须为 1 至 120 字")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	result, err := queryRows(ctx, tx, func(row scanner) (OrganizationDepartmentOption, error) {
		var option OrganizationDepartmentOption
		err := row.Scan(&option.ID, &option.Key, &option.Name, &option.ParentKey)
		return option, err
	}, `SELECT department.id, department.department_key, department.name, COALESCE(parent.department_key, '')
		FROM tenant_departments department
		LEFT JOIN tenant_departments parent ON (parent.tenant_id, parent.id) = (department.tenant_id, department.parent_id)
		WHERE department.tenant_id = $1 AND department.active AND department.name COLLATE "C" = $2
		ORDER BY department.department_key COLLATE "C"`, actor.TenantID, name)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func validOrganizationDepartmentName(name string) bool {
	return utf8.ValidString(name) && configText(name, 120)
}
