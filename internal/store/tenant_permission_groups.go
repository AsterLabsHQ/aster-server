package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

type TenantPermissionGroupSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	Active   bool   `json:"active"`
	SpaceID  string `json:"spaceId,omitempty"`
}

type TenantPermissionGroup struct {
	TenantPermissionGroupSummary
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
}

type CreateTenantPermissionGroupInput struct {
	Name          string    `json:"name"`
	MemberIDs     []string  `json:"memberIds"`
	DepartmentIDs *[]string `json:"departmentIds,omitempty"`
}

type UpdateTenantPermissionGroupInput struct {
	Name          string    `json:"name"`
	Revision      int64     `json:"revision"`
	Active        bool      `json:"active"`
	MemberIDs     []string  `json:"memberIds"`
	DepartmentIDs *[]string `json:"departmentIds,omitempty"`
}

func (s *Store) TenantPermissionGroups(ctx context.Context, actor Principal) ([]TenantPermissionGroupSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return nil, err
	}
	groups, err := listPermissionGroups(ctx, tx, actor.TenantID, "", true)
	if err != nil {
		return nil, err
	}
	return groups, tx.Commit()
}

func (s *Store) SpacePermissionGroups(ctx context.Context, actor Principal, spaceID string) ([]TenantPermissionGroupSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	groups, err := listPermissionGroups(ctx, tx, actor.TenantID, spaceID, true)
	if err != nil {
		return nil, err
	}
	return groups, tx.Commit()
}

func (s *Store) ProjectPermissionGroups(ctx context.Context, actor Principal, projectID string) ([]TenantPermissionGroupSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, projectID).Scan(&spaceID); err != nil {
		return nil, err
	}
	groups, err := listPermissionGroups(ctx, tx, actor.TenantID, spaceID, true)
	if err != nil {
		return nil, err
	}
	return groups, tx.Commit()
}

const permissionGroupColumns = `id, name, revision, active, COALESCE(space_id, '')`

func listPermissionGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, includeTenant bool) ([]TenantPermissionGroupSummary, error) {
	return queryRows(ctx, tx, scanTenantPermissionGroup, `SELECT `+permissionGroupColumns+`
		FROM tenant_permission_groups WHERE tenant_id = $1 AND (space_id = $2 OR ($3 AND space_id IS NULL))
		ORDER BY name, id`, tenantID, spaceID, includeTenant)
}

func scanTenantPermissionGroup(row scanner) (TenantPermissionGroupSummary, error) {
	var group TenantPermissionGroupSummary
	err := row.Scan(&group.ID, &group.Name, &group.Revision, &group.Active, &group.SpaceID)
	return group, err
}

func (s *Store) TenantPermissionGroup(ctx context.Context, actor Principal, groupID string) (TenantPermissionGroup, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return TenantPermissionGroup{}, err
	}
	group, err := loadPermissionGroup(ctx, tx, actor.TenantID, "", groupID, false)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, tx.Commit()
}

func loadPermissionGroup(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string, write bool) (TenantPermissionGroup, error) {
	query := `SELECT ` + permissionGroupColumns + ` FROM tenant_permission_groups WHERE tenant_id = $1 AND id = $2
		AND space_id IS NOT DISTINCT FROM NULLIF($3::text, '')`
	if write {
		query += " FOR UPDATE"
	}
	summary, err := scanTenantPermissionGroup(tx.QueryRowContext(ctx, query, tenantID, groupID, spaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return TenantPermissionGroup{}, missing("permission_group_not_found", "权限组不存在或无法访问")
	}
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	members, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT member_id FROM tenant_permission_group_members WHERE tenant_id = $1 AND group_id = $2`, tenantID, groupID)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	slices.Sort(members)
	departments, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT department_id FROM tenant_permission_group_departments WHERE (tenant_id, group_id) = ($1, $2)
		ORDER BY department_id COLLATE "C"`, tenantID, groupID)
	return TenantPermissionGroup{TenantPermissionGroupSummary: summary, MemberIDs: members, DepartmentIDs: departments}, err
}

func (s *Store) CreateTenantPermissionGroup(ctx context.Context, actor Principal, input CreateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	name, members, err := normalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	departments, err := normalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return TenantPermissionGroup{}, err
	}
	group, err := createPermissionGroup(ctx, tx, actor, "", name, members, departments)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, tx.Commit()
}

func (s *Store) UpdateTenantPermissionGroup(ctx context.Context, actor Principal, groupID string, input UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	if input.Revision < 1 {
		return TenantPermissionGroup{}, invalid("invalid_revision", "请提供有效的权限组修订号")
	}
	name, members, err := normalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	departments, err := normalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return TenantPermissionGroup{}, err
	}
	group, err := loadPermissionGroup(ctx, tx, actor.TenantID, "", groupID, true)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	if input.Revision != group.Revision {
		return TenantPermissionGroup{}, conflict("stale_permission_group_revision", "权限组已更新，请刷新后重试")
	}
	group, err = replacePermissionGroup(ctx, tx, actor, group, name, input.Active, members, departments)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, tx.Commit()
}

func createPermissionGroup(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, name string, members, departments []string) (TenantPermissionGroup, error) {
	if err := validateActivePermissionGroupMembers(ctx, tx, actor.TenantID, spaceID, members); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := validateActivePermissionGroupDepartments(ctx, tx, actor.TenantID, departments); err != nil {
		return TenantPermissionGroup{}, err
	}
	group := TenantPermissionGroup{
		TenantPermissionGroupSummary: TenantPermissionGroupSummary{ID: uuid.NewString(), Name: name, Revision: 1, Active: true, SpaceID: spaceID},
		MemberIDs:                    members,
		DepartmentIDs:                sliceOrEmpty(departments),
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_permission_groups (tenant_id, id, name, revision, active, space_id)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6::text, ''))`, actor.TenantID, group.ID, group.Name, group.Revision, group.Active, spaceID); err != nil {
		return TenantPermissionGroup{}, permissionGroupWriteError(err)
	}
	if err := updatePermissionGroupMembers(ctx, tx, actor.TenantID, group.ID, members, nil); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := updatePermissionGroupDepartments(ctx, tx, actor.TenantID, group.ID, departments, nil); err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, appendPermissionGroupChange(ctx, tx, actor, nil, group)
}

func replacePermissionGroup(ctx context.Context, tx *sql.Tx, actor Principal, before TenantPermissionGroup, name string, active bool, members, departments []string) (TenantPermissionGroup, error) {
	if departments == nil {
		departments = before.DepartmentIDs
	}
	if name == before.Name && active == before.Active && slices.Equal(members, before.MemberIDs) && slices.Equal(departments, before.DepartmentIDs) {
		return before, nil
	}
	group := before
	added := permissionGroupDifference(members, group.MemberIDs)
	removed := permissionGroupDifference(group.MemberIDs, members)
	addedDepartments := permissionGroupDifference(departments, group.DepartmentIDs)
	removedDepartments := permissionGroupDifference(group.DepartmentIDs, departments)
	if err := validateActivePermissionGroupMembers(ctx, tx, actor.TenantID, group.SpaceID, added); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := validateActivePermissionGroupDepartments(ctx, tx, actor.TenantID, addedDepartments); err != nil {
		return TenantPermissionGroup{}, err
	}
	group.Name, group.Active, group.MemberIDs, group.DepartmentIDs = name, active, members, departments
	group.Revision++
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_permission_groups SET name = $3, revision = $4, active = $5
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID, group.ID, group.Name, group.Revision, group.Active); err != nil {
		return TenantPermissionGroup{}, permissionGroupWriteError(err)
	}
	if err := updatePermissionGroupMembers(ctx, tx, actor.TenantID, group.ID, added, removed); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := updatePermissionGroupDepartments(ctx, tx, actor.TenantID, group.ID, addedDepartments, removedDepartments); err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, appendPermissionGroupChange(ctx, tx, actor, &before, group)
}

func normalizePermissionGroupInput(name string, members []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || !configText(name, 120) {
		return "", nil, invalid("invalid_permission_group_name", "权限组名称须为 1 至 120 字")
	}
	if !validDefinitionIDs(members, 1000) {
		return "", nil, invalid("invalid_permission_group_members", "权限组最多包含 1000 个有效且不重复的成员标识")
	}
	normalized := sliceOrEmpty(slices.Clone(members))
	slices.Sort(normalized)
	return name, normalized, nil
}

func normalizePermissionGroupDepartments(input *[]string) ([]string, error) {
	if input == nil {
		return nil, nil
	}
	if !validDefinitionIDs(*input, 1000) {
		return nil, invalid("invalid_permission_group_departments", "权限组最多包含 1000 个有效且不重复的部门标识")
	}
	departments := sliceOrEmpty(slices.Clone(*input))
	for _, id := range departments {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return nil, invalid("invalid_permission_group_departments", "请选择有效的部门标识")
		}
	}
	slices.Sort(departments)
	return departments, nil
}

func permissionGroupDifference(all, other []string) []string {
	var difference []string
	for _, id := range all {
		if _, exists := slices.BinarySearch(other, id); !exists {
			difference = append(difference, id)
		}
	}
	return difference
}

func validateActivePermissionGroupMembers(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_members tm
		WHERE tm.tenant_id = $1 AND tm.disabled_at IS NULL AND tm.id = ANY($2::text[])
		  AND ($3::text = '' OR EXISTS (SELECT 1 FROM space_effective_members sm
			WHERE (sm.tenant_id, sm.space_id, sm.member_id) = (tm.tenant_id, $3, tm.id)))`, tenantID, memberIDs, spaceID).Scan(&count); err != nil {
		return err
	}
	if count != len(memberIDs) {
		if spaceID != "" {
			return invalid("invalid_permission_group_members", "新增的权限组成员须为当前空间的已启用成员")
		}
		return invalid("invalid_permission_group_members", "新增的权限组成员须为当前租户已启用的成员")
	}
	return nil
}

func updatePermissionGroupMembers(ctx context.Context, tx *sql.Tx, tenantID, groupID string, added, removed []string) error {
	if len(removed) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_permission_group_members
			WHERE tenant_id = $1 AND group_id = $2 AND member_id = ANY($3::text[])`, tenantID, groupID, removed); err != nil {
			return err
		}
	}
	if len(added) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id)
		SELECT $1, $2, member.id FROM unnest($3::text[]) AS member(id)`, tenantID, groupID, added)
	return err
}

func validateActivePermissionGroupDepartments(ctx context.Context, tx *sql.Tx, tenantID string, departmentIDs []string) error {
	if len(departmentIDs) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_departments WHERE tenant_id = $1 AND id = ANY($2::text[]) AND active`,
		tenantID, departmentIDs).Scan(&count); err != nil {
		return err
	}
	if count != len(departmentIDs) {
		return invalid("invalid_permission_group_departments", "新增的部门须为当前租户的启用部门")
	}
	return nil
}

func updatePermissionGroupDepartments(ctx context.Context, tx *sql.Tx, tenantID, groupID string, added, removed []string) error {
	if len(removed) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_permission_group_departments
			WHERE tenant_id = $1 AND group_id = $2 AND department_id = ANY($3::text[])`, tenantID, groupID, removed); err != nil {
			return err
		}
	}
	if len(added) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_permission_group_departments (tenant_id, group_id, department_id)
		SELECT $1, $2, department.id FROM unnest($3::text[]) AS department(id)`, tenantID, groupID, added)
	return err
}

func appendPermissionGroupEvent(ctx context.Context, tx *sql.Tx, actor Principal, group TenantPermissionGroup, eventType string) error {
	after, err := json.Marshal(group)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tenant_permission_group_events
		(tenant_id, group_id, revision, actor_member_id, request_id, event_type, after_state)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, actor.TenantID, group.ID, group.Revision, actor.MemberID, actor.RequestID, eventType, string(after))
	return err
}

func permissionGroupWriteError(err error) error {
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" {
		switch duplicate.ConstraintName {
		case "tenant_permission_group_name_unique":
			return conflict("permission_group_name_conflict", "此租户中已存在同名权限组")
		case "space_permission_group_name_unique":
			return conflict("permission_group_name_conflict", "此空间中已存在同名权限组")
		}
	}
	return err
}
