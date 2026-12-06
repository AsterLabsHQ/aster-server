package store

import (
	"context"
	"database/sql"
)

type SpaceDepartmentGrants struct {
	Revision            int64    `json:"revision"`
	AdminDepartmentIDs  []string `json:"adminDepartmentIds"`
	MemberDepartmentIDs []string `json:"memberDepartmentIds"`
}

type SpaceDepartmentGrantsInput SpaceDepartmentGrants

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
