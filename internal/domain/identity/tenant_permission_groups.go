package identity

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

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/identitycontract"
	platformdb "ones.local/backend/internal/platform/db"
)

type TenantPermissionGroupSummary = identitycontract.TenantPermissionGroupSummary
type TenantPermissionGroup = identitycontract.TenantPermissionGroup
type CreateTenantPermissionGroupInput = identitycontract.CreateTenantPermissionGroupInput
type UpdateTenantPermissionGroupInput = identitycontract.UpdateTenantPermissionGroupInput

const permissionGroupColumns = `id, name, revision, active, COALESCE(space_id, '')`

func (s *Service) TenantPermissionGroups(ctx context.Context, subject authz.Subject) ([]TenantPermissionGroupSummary, error) {
	var groups []TenantPermissionGroupSummary
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagement(ctx, tx, subject); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+permissionGroupColumns+`
			FROM tenant_permission_groups WHERE tenant_id = $1 AND space_id IS NULL
			ORDER BY name, id`, subject.TenantID())
		if err != nil {
			return err
		}
		groups, err = platformdb.ScanRows(rows, scanTenantPermissionGroup)
		return err
	})
	return groups, err
}

func scanTenantPermissionGroup(row platformdb.RowScanner) (TenantPermissionGroupSummary, error) {
	var group TenantPermissionGroupSummary
	err := row.Scan(&group.ID, &group.Name, &group.Revision, &group.Active, &group.SpaceID)
	return group, err
}

func scanPermissionGroupReference(row platformdb.RowScanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func (s *Service) TenantPermissionGroup(ctx context.Context, subject authz.Subject, groupID string) (TenantPermissionGroup, error) {
	var group TenantPermissionGroup
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagement(ctx, tx, subject); err != nil {
			return err
		}
		var err error
		group, err = loadTenantPermissionGroup(ctx, tx, subject.TenantID(), groupID, false)
		return err
	})
	return group, err
}

func loadTenantPermissionGroup(ctx context.Context, tx *sql.Tx, tenantID, groupID string, write bool) (TenantPermissionGroup, error) {
	const query = `SELECT ` + permissionGroupColumns + ` FROM tenant_permission_groups
		WHERE (tenant_id, id) = ($1, $2) AND space_id IS NULL`
	var row *sql.Row
	if write {
		row = tx.QueryRowContext(ctx, query+" FOR UPDATE", tenantID, groupID)
	} else {
		row = tx.QueryRowContext(ctx, query, tenantID, groupID)
	}
	summary, err := scanTenantPermissionGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantPermissionGroup{}, missing("permission_group_not_found", "权限组不存在或无法访问")
	}
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	memberRows, err := tx.QueryContext(ctx, `SELECT member_id FROM tenant_permission_group_members
		WHERE tenant_id = $1 AND group_id = $2`, tenantID, groupID)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	members, err := platformdb.ScanRows(memberRows, scanPermissionGroupReference)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	slices.Sort(members)
	departmentRows, err := tx.QueryContext(ctx, `SELECT department_id FROM tenant_permission_group_departments
		WHERE (tenant_id, group_id) = ($1, $2) ORDER BY department_id COLLATE "C"`, tenantID, groupID)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	departments, err := platformdb.ScanRows(departmentRows, scanPermissionGroupReference)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	return TenantPermissionGroup{TenantPermissionGroupSummary: summary, MemberIDs: members, DepartmentIDs: departments}, nil
}

func (s *Service) CreateTenantPermissionGroup(ctx context.Context, subject authz.Subject, requestID string, input CreateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	name, members, err := normalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	departments, err := normalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	var group TenantPermissionGroup
	err = s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := requireTenantManagementWrite(ctx, tx, subject); err != nil {
			return err
		}
		created, err := createPermissionGroup(ctx, tx, subject.TenantID(), "", name, members, departments)
		if err != nil {
			return err
		}
		if err := appendPermissionGroupEvent(ctx, tx, subject, requestID, created, "tenant.permission_group_created"); err != nil {
			return err
		}
		group = created
		return nil
	})
	return group, err
}

func (s *Service) UpdateTenantPermissionGroup(ctx context.Context, subject authz.Subject, requestID, groupID string, input UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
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
	var group TenantPermissionGroup
	err = s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := requireTenantManagementWrite(ctx, tx, subject); err != nil {
			return err
		}
		before, err := loadTenantPermissionGroup(ctx, tx, subject.TenantID(), groupID, true)
		if err != nil {
			return err
		}
		if input.Revision != before.Revision {
			return conflict("stale_permission_group_revision", "权限组已更新，请刷新后重试")
		}
		updated, err := replacePermissionGroup(ctx, tx, subject.TenantID(), before, name, input.Active, members, departments)
		if err != nil {
			return err
		}
		if updated.Revision != before.Revision {
			if err := appendPermissionGroupEvent(ctx, tx, subject, requestID, updated, "tenant.permission_group_updated"); err != nil {
				return err
			}
		}
		group = updated
		return nil
	})
	return group, err
}

// CreateSpacePermissionGroup writes into the transaction in scope. The caller
// supplies normalized input after live space-admin authorization and locking,
// and writes the space event in the same transaction before committing.
func (s *Service) CreateSpacePermissionGroup(ctx context.Context, scope authz.Context, name string, members, departments []string) (TenantPermissionGroup, error) {
	if scope.Transaction() == nil || scope.Permission().ID() != "space.manage" || scope.SpaceID() == "" {
		return TenantPermissionGroup{}, authz.ErrInvalidContext
	}
	return createPermissionGroup(ctx, scope.Transaction(), scope.TenantID(), scope.SpaceID(), name, members, departments)
}

// ReplaceSpacePermissionGroup uses the prior revision read under the caller's
// group lock. A changed revision requires a space event in the same transaction.
func (s *Service) ReplaceSpacePermissionGroup(ctx context.Context, scope authz.Context, before TenantPermissionGroup, name string, active bool, members, departments []string) (TenantPermissionGroup, error) {
	if scope.Transaction() == nil || scope.Permission().ID() != "space.manage" || scope.SpaceID() == "" || before.SpaceID != scope.SpaceID() {
		return TenantPermissionGroup{}, authz.ErrInvalidContext
	}
	return replacePermissionGroup(ctx, scope.Transaction(), scope.TenantID(), before, name, active, members, departments)
}

func createPermissionGroup(ctx context.Context, tx *sql.Tx, tenantID, spaceID, name string, members, departments []string) (TenantPermissionGroup, error) {
	if err := validateActivePermissionGroupMembers(ctx, tx, tenantID, spaceID, members); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := validateActivePermissionGroupDepartments(ctx, tx, tenantID, departments); err != nil {
		return TenantPermissionGroup{}, err
	}
	group := TenantPermissionGroup{
		TenantPermissionGroupSummary: TenantPermissionGroupSummary{ID: uuid.NewString(), Name: name, Revision: 1, Active: true, SpaceID: spaceID},
		MemberIDs:                    members,
		DepartmentIDs:                sliceOrEmpty(departments),
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_permission_groups (tenant_id, id, name, revision, active, space_id)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6::text, ''))`, tenantID, group.ID, group.Name, group.Revision, group.Active, spaceID); err != nil {
		return TenantPermissionGroup{}, permissionGroupWriteError(err)
	}
	if err := updatePermissionGroupMembers(ctx, tx, tenantID, group.ID, members, nil); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := updatePermissionGroupDepartments(ctx, tx, tenantID, group.ID, departments, nil); err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, nil
}

func replacePermissionGroup(ctx context.Context, tx *sql.Tx, tenantID string, before TenantPermissionGroup, name string, active bool, members, departments []string) (TenantPermissionGroup, error) {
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
	if err := validateActivePermissionGroupMembers(ctx, tx, tenantID, group.SpaceID, added); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := validateActivePermissionGroupDepartments(ctx, tx, tenantID, addedDepartments); err != nil {
		return TenantPermissionGroup{}, err
	}
	group.Name, group.Active, group.MemberIDs, group.DepartmentIDs = name, active, members, departments
	group.Revision++
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_permission_groups SET name = $3, revision = $4, active = $5
		WHERE tenant_id = $1 AND id = $2`, tenantID, group.ID, group.Name, group.Revision, group.Active); err != nil {
		return TenantPermissionGroup{}, permissionGroupWriteError(err)
	}
	if err := updatePermissionGroupMembers(ctx, tx, tenantID, group.ID, added, removed); err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := updatePermissionGroupDepartments(ctx, tx, tenantID, group.ID, addedDepartments, removedDepartments); err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, nil
}

func validPermissionGroupIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func normalizePermissionGroupInput(name string, members []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || !configText(name, 120) {
		return "", nil, invalid("invalid_permission_group_name", "权限组名称须为 1 至 120 字")
	}
	if !validPermissionGroupIDs(members, 1000) {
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
	if !validPermissionGroupIDs(*input, 1000) {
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

func appendPermissionGroupEvent(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID string, group TenantPermissionGroup, eventType string) error {
	after, err := json.Marshal(group)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tenant_permission_group_events
		(tenant_id, group_id, revision, actor_member_id, request_id, event_type, after_state)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, subject.TenantID(), group.ID, group.Revision, subject.MemberID(), requestID, eventType, string(after))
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
