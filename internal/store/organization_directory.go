package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	maxOrganizationDepartments     = 1000
	maxOrganizationDepartmentLinks = 10000
	maxOrganizationDepartmentDepth = 32
)

type OrganizationDirectory struct {
	Revision       int64                       `json:"revision"`
	Departments    []OrganizationDepartment    `json:"departments"`
	ReportingLines []OrganizationReportingLine `json:"reportingLines"`
}

type OrganizationDirectoryInput struct {
	Revision       int64                         `json:"revision"`
	Departments    []OrganizationDepartmentInput `json:"departments"`
	ReportingLines *[]OrganizationReportingLine  `json:"reportingLines,omitempty"`
}

type OrganizationDepartment struct {
	ID        string   `json:"id"`
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	ParentKey string   `json:"parentKey,omitempty"`
	Active    bool     `json:"active"`
	MemberIDs []string `json:"memberIds"`
}

type OrganizationDepartmentInput struct {
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	ParentKey string   `json:"parentKey,omitempty"`
	Active    bool     `json:"active"`
	MemberIDs []string `json:"memberIds"`
}

type OrganizationDepartmentOption struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Name      string `json:"name"`
	ParentKey string `json:"parentKey,omitempty"`
}

func (s *Store) OrganizationDirectory(ctx context.Context, actor Principal) (OrganizationDirectory, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return OrganizationDirectory{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return OrganizationDirectory{}, err
	}
	directory, err := readOrganizationDirectory(ctx, tx, actor.TenantID)
	if err != nil {
		return OrganizationDirectory{}, err
	}
	return directory, tx.Commit()
}

func (s *Store) ReplaceOrganizationDirectory(ctx context.Context, actor Principal, input OrganizationDirectoryInput) (OrganizationDirectory, error) {
	departments, err := normalizeOrganizationDirectory(input)
	if err != nil {
		return OrganizationDirectory{}, err
	}
	reportingLines, err := normalizeOrganizationReportingLines(input.ReportingLines)
	if err != nil {
		return OrganizationDirectory{}, err
	}
	for {
		result, err := s.replaceOrganizationDirectory(ctx, actor, input.Revision, departments, reportingLines)
		if !errors.Is(err, errOrganizationDirectoryLocksBusy) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return OrganizationDirectory{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (s *Store) replaceOrganizationDirectory(ctx context.Context, actor Principal, revision int64,
	departments []OrganizationDepartmentInput, reportingLines []OrganizationReportingLine,
) (OrganizationDirectory, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OrganizationDirectory{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return OrganizationDirectory{}, err
	}
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return OrganizationDirectory{}, err
	}
	current, err := readOrganizationDirectory(ctx, tx, actor.TenantID)
	if err != nil {
		return OrganizationDirectory{}, err
	}
	if current.Revision != revision {
		return OrganizationDirectory{}, staleOrganizationDirectory()
	}
	departmentsChanged := !slices.EqualFunc(current.Departments, departments, sameOrganizationDepartment)
	reportingChanged := reportingLines != nil && !slices.Equal(current.ReportingLines, reportingLines)
	if !departmentsChanged && !reportingChanged {
		return current, tx.Commit()
	}
	result := current
	result.Revision++
	if reportingChanged {
		if err := validateOrganizationReportingMembers(ctx, tx, actor.TenantID, current.ReportingLines, reportingLines); err != nil {
			return OrganizationDirectory{}, err
		}
		if err := lockOrganizationReportingProjects(ctx, tx, actor.TenantID); err != nil {
			return OrganizationDirectory{}, err
		}
		result.ReportingLines = reportingLines
	}
	var removed, spaces []string
	if departmentsChanged {
		previous := indexBy(current.Departments, func(department OrganizationDepartment) string { return department.Key })
		if err := validateOrganizationDepartmentMembers(ctx, tx, actor.TenantID, departments, previous); err != nil {
			return OrganizationDirectory{}, err
		}
		result.Departments, removed, err = nextOrganizationDepartments(departments, previous)
		if err != nil {
			return OrganizationDirectory{}, err
		}
		spaces, err = lockOrganizationDirectorySpaces(ctx, tx, actor.TenantID)
		if err != nil {
			return OrganizationDirectory{}, err
		}
		if err := lockOrganizationDepartmentGroups(ctx, tx, actor.TenantID, spaces); err != nil {
			return OrganizationDirectory{}, err
		}
		if err := requireRemovedDepartmentsUnbound(ctx, tx, actor.TenantID, removed); err != nil {
			return OrganizationDirectory{}, err
		}
	}
	if err := saveOrganizationDirectory(ctx, tx, actor, result, removed, spaces, departmentsChanged, reportingChanged); err != nil {
		return OrganizationDirectory{}, err
	}
	return result, tx.Commit()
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

func readOrganizationDirectory(ctx context.Context, tx *sql.Tx, tenantID string) (OrganizationDirectory, error) {
	result := OrganizationDirectory{Departments: []OrganizationDepartment{}, ReportingLines: []OrganizationReportingLine{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM tenant_organization_directories WHERE tenant_id=$1), 0)`,
		tenantID).Scan(&result.Revision); err != nil || result.Revision == 0 {
		return result, err
	}
	departments, err := queryRows(ctx, tx, func(row scanner) (OrganizationDepartment, error) {
		var department OrganizationDepartment
		var members []byte
		if err := row.Scan(&department.ID, &department.Key, &department.Name, &department.ParentKey, &department.Active, &members); err != nil {
			return OrganizationDepartment{}, err
		}
		if err := json.Unmarshal(members, &department.MemberIDs); err != nil {
			return OrganizationDepartment{}, err
		}
		return department, nil
	}, `SELECT department.id, department.department_key, department.name, COALESCE(parent.department_key, ''), department.active,
			COALESCE((SELECT jsonb_agg(member.member_id ORDER BY member.member_id COLLATE "C") FROM tenant_department_members member
				WHERE (member.tenant_id, member.department_id) = (department.tenant_id, department.id)), '[]'::jsonb)
		FROM tenant_departments department
		LEFT JOIN tenant_departments parent ON (parent.tenant_id, parent.id) = (department.tenant_id, department.parent_id)
		WHERE department.tenant_id = $1 ORDER BY department.department_key COLLATE "C"`, tenantID)
	if err != nil {
		return OrganizationDirectory{}, err
	}
	result.Departments = departments
	result.ReportingLines, err = readOrganizationReportingLines(ctx, tx, tenantID)
	return result, err
}

func normalizeOrganizationDirectory(input OrganizationDirectoryInput) ([]OrganizationDepartmentInput, error) {
	if input.Revision < 0 || input.Departments == nil || len(input.Departments) > maxOrganizationDepartments {
		return nil, invalidOrganizationDirectory("请提供有效的目录修订号及完整的部门列表，最多包含 1000 个部门")
	}
	departments := slices.Clone(input.Departments)
	slices.SortFunc(departments, func(a, b OrganizationDepartmentInput) int { return cmp.Compare(a.Key, b.Key) })
	links := 0
	for i := range departments {
		department := &departments[i]
		department.Name = strings.TrimSpace(department.Name)
		if !configIdentifier.MatchString(department.Key) || (i > 0 && departments[i-1].Key == department.Key) ||
			!validOrganizationDepartmentName(department.Name) || (department.ParentKey != "" && !configIdentifier.MatchString(department.ParentKey)) {
			return nil, invalidOrganizationDirectory("部门须有唯一有效的键、名称和上级部门键")
		}
		links += len(department.MemberIDs)
		if links > maxOrganizationDepartmentLinks || !validDefinitionIDs(department.MemberIDs, maxOrganizationDepartmentLinks) {
			return nil, invalidOrganizationDepartmentMembers("目录最多包含 10000 条成员关联，每个部门内的成员标识须有效且不重复")
		}
		department.MemberIDs = sliceOrEmpty(slices.Clone(department.MemberIDs))
		slices.Sort(department.MemberIDs)
	}
	if err := validateOrganizationDepartmentTree(departments); err != nil {
		return nil, err
	}
	return departments, nil
}

func validOrganizationDepartmentName(name string) bool {
	return utf8.ValidString(name) && configText(name, 120)
}

func invalidOrganizationDirectory(message string) error {
	return invalid("invalid_organization_directory", message)
}

func invalidOrganizationDepartmentMembers(message string) error {
	return invalid("invalid_organization_department_members", message)
}

func staleOrganizationDirectory() error {
	return conflict("stale_organization_directory_revision", "组织目录已更新，请刷新后重试")
}

func validateOrganizationDepartmentTree(departments []OrganizationDepartmentInput) error {
	indexed := indexBy(departments, func(department OrganizationDepartmentInput) string { return department.Key })
	children := make(map[string][]string, len(departments))
	for _, department := range departments {
		if department.ParentKey != "" {
			parent, exists := indexed[department.ParentKey]
			if !exists {
				return invalidOrganizationDirectory("上级部门须属于当前目录")
			}
			if department.Active && !parent.Active {
				return invalidOrganizationDirectory("启用的部门须有启用的上级部门")
			}
		}
		children[department.ParentKey] = append(children[department.ParentKey], department.Key)
	}
	level := children[""]
	visited := 0
	for depth := 1; len(level) != 0; depth++ {
		if depth > maxOrganizationDepartmentDepth {
			return invalidOrganizationDirectory("部门最多嵌套 32 层")
		}
		visited += len(level)
		var next []string
		for _, key := range level {
			next = append(next, children[key]...)
		}
		level = next
	}
	if visited != len(departments) {
		return invalidOrganizationDirectory("部门的上级关系不能成环")
	}
	return nil
}

func sameOrganizationDepartment(before OrganizationDepartment, after OrganizationDepartmentInput) bool {
	return before.Key == after.Key && before.Name == after.Name && before.ParentKey == after.ParentKey && before.Active == after.Active &&
		slices.Equal(before.MemberIDs, after.MemberIDs)
}

func validateOrganizationDepartmentMembers(ctx context.Context, tx *sql.Tx, tenantID string, departments []OrganizationDepartmentInput,
	previous map[string]OrganizationDepartment,
) error {
	members := make(map[string]bool)
	for _, department := range departments {
		for _, id := range department.MemberIDs {
			// A retained link remains valid when its tenant member is disabled.
			_, retained := slices.BinarySearch(previous[department.Key].MemberIDs, id)
			members[id] = members[id] || !retained
		}
	}
	if len(members) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(members))
	activeRequired := make([]string, 0, len(ids))
	for _, id := range ids {
		if members[id] {
			activeRequired = append(activeRequired, id)
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_members WHERE tenant_id=$1 AND id=ANY($2::text[])
		AND (disabled_at IS NULL OR id <> ALL(COALESCE($3::text[],ARRAY[]::text[])))`, tenantID, ids, activeRequired).Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return invalidOrganizationDepartmentMembers("部门成员须属于当前租户，新增关联须使用已启用的成员")
	}
	return nil
}

func nextOrganizationDepartments(departments []OrganizationDepartmentInput, previous map[string]OrganizationDepartment) ([]OrganizationDepartment, []string, error) {
	result := make([]OrganizationDepartment, 0, len(departments))
	for _, item := range departments {
		id := previous[item.Key].ID
		if id == "" {
			var err error
			id, err = newSystemID()
			if err != nil {
				return nil, nil, err
			}
		}
		result = append(result, OrganizationDepartment{ID: id, Key: item.Key, Name: item.Name,
			ParentKey: item.ParentKey, Active: item.Active, MemberIDs: item.MemberIDs})
		delete(previous, item.Key)
	}
	removed := make([]string, 0, len(previous))
	for _, department := range previous {
		removed = append(removed, department.ID)
	}
	slices.Sort(removed)
	return result, removed, nil
}

var errOrganizationDirectoryLocksBusy = errors.New("organization directory access scopes are locked")

func organizationDirectoryLockError(err error) error {
	var lockError *pgconn.PgError
	if errors.As(err, &lockError) && lockError.Code == "55P03" {
		return errOrganizationDirectoryLocksBusy
	}
	return err
}

func lockOrganizationDirectorySpaces(ctx context.Context, tx *sql.Tx, tenantID string) ([]string, error) {
	// A directory change can revoke space roles without changing a grant row.
	// Lock each space whose current authorization depends on the directory.
	spaces, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT space.id FROM spaces space WHERE space.tenant_id=$1 AND EXISTS (
		SELECT 1 FROM space_department_grants grant_row
		WHERE (grant_row.tenant_id, grant_row.space_id) = (space.tenant_id, space.id))
		ORDER BY space.id COLLATE "C" FOR UPDATE OF space NOWAIT`, tenantID)
	return spaces, organizationDirectoryLockError(err)
}

func lockOrganizationDepartmentGroups(ctx context.Context, tx *sql.Tx, tenantID string, spaces []string) error {
	// A local custom group can lose effective members even if it has no
	// department binding of its own. In-flight writes can hold several groups
	// in a different order, so release all locks and retry on contention.
	_, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		WHERE permission_group.tenant_id=$1 AND (permission_group.space_id = ANY($2::text[]) OR EXISTS (
			SELECT 1 FROM tenant_permission_group_departments binding
			WHERE (binding.tenant_id, binding.group_id) = (permission_group.tenant_id, permission_group.id)))
		ORDER BY permission_group.id COLLATE "C" FOR UPDATE OF permission_group NOWAIT`, tenantID, spaces)
	return organizationDirectoryLockError(err)
}

func requireRemovedDepartmentsUnbound(ctx context.Context, tx *sql.Tx, tenantID string, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	var referenced bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_permission_group_departments
		WHERE tenant_id=$1 AND department_id=ANY($2::text[])
		UNION ALL SELECT 1 FROM space_department_grants WHERE tenant_id=$1 AND department_id=ANY($2::text[])
		UNION ALL SELECT 1 FROM tenant_planning_team_departments WHERE tenant_id=$1 AND department_id=ANY($2::text[]))`,
		tenantID, removed).Scan(&referenced); err != nil {
		return err
	}
	if referenced {
		return conflict("organization_department_in_use", "空间角色、权限组或规划团队仍引用该部门，请先解除引用或保留停用的部门")
	}
	return nil
}

func saveOrganizationDirectory(ctx context.Context, tx *sql.Tx, actor Principal, directory OrganizationDirectory, removed, spaces []string,
	departmentsChanged, reportingChanged bool,
) error {
	snapshot, err := json.Marshal(directory)
	if err != nil {
		return err
	}
	head, err := tx.ExecContext(ctx, `INSERT INTO tenant_organization_directories (tenant_id, revision) VALUES ($1, $2)
		ON CONFLICT (tenant_id) DO UPDATE SET revision=EXCLUDED.revision
		WHERE tenant_organization_directories.revision = EXCLUDED.revision-1`, actor.TenantID, directory.Revision)
	if err != nil {
		return err
	}
	count, err := head.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return staleOrganizationDirectory()
	}
	if departmentsChanged {
		if err := saveOrganizationDepartments(ctx, tx, actor.TenantID, string(snapshot), removed, spaces); err != nil {
			return err
		}
	}
	if reportingChanged {
		if err := saveOrganizationReportingLines(ctx, tx, actor.TenantID, string(snapshot)); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tenant_organization_directory_events (tenant_id,revision,actor_member_id,request_id,snapshot)
		VALUES ($1,$2,$3,$4,$5::jsonb)`, actor.TenantID, directory.Revision, actor.MemberID, actor.RequestID, string(snapshot))
	return err
}

func saveOrganizationDepartments(ctx context.Context, tx *sql.Tx, tenantID, snapshot string, removed, spaces []string) error {
	if _, err := tx.ExecContext(ctx, `WITH desired AS MATERIALIZED (
		SELECT id, key, name, "parentKey", active FROM jsonb_to_recordset($2::jsonb->'departments')
			AS department(id text, key text, name text, "parentKey" text, active boolean)
	)
	INSERT INTO tenant_departments (tenant_id, id, department_key, name, parent_id, active)
	SELECT $1, child.id, child.key, child.name, parent.id, child.active FROM desired child LEFT JOIN desired parent ON parent.key=child."parentKey"
	ON CONFLICT (tenant_id, id) DO UPDATE SET name=EXCLUDED.name,parent_id=EXCLUDED.parent_id,active=EXCLUDED.active
	WHERE (tenant_departments.name,tenant_departments.parent_id,tenant_departments.active)
		IS DISTINCT FROM (EXCLUDED.name,EXCLUDED.parent_id,EXCLUDED.active)`, tenantID, snapshot); err != nil {
		return err
	}
	if len(removed) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_departments WHERE tenant_id=$1 AND id=ANY($2::text[])`, tenantID, removed); err != nil {
			return err
		}
	}
	if err := saveOrganizationMembership(ctx, tx, tenantID, snapshot); err != nil {
		return err
	}
	if err := rebuildOrganizationDepartmentAncestors(ctx, tx, tenantID); err != nil {
		return err
	}
	if len(spaces) != 0 {
		var adminMissing bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM unnest($2::text[]) AS affected(space_id) WHERE NOT EXISTS (
				SELECT 1 FROM space_effective_members member
				WHERE (member.tenant_id,member.space_id,member.role) = ($1,affected.space_id,'admin')))`,
			tenantID, spaces).Scan(&adminMissing); err != nil {
			return err
		}
		if adminMissing {
			return conflict("last_space_admin", "空间至少需要保留一位管理员")
		}
	}
	return nil
}

func saveOrganizationMembership(ctx context.Context, tx *sql.Tx, tenantID, snapshot string) error {
	// Removed and added links are disjoint, so the two mutations may share one snapshot.
	_, err := tx.ExecContext(ctx, `WITH desired AS MATERIALIZED (
		SELECT department.id AS department_id, member.id AS member_id
		FROM jsonb_to_recordset($2::jsonb->'departments') AS department(id text, "memberIds" jsonb)
		CROSS JOIN LATERAL jsonb_array_elements_text(department."memberIds") AS member(id)
	), removed AS (
		DELETE FROM tenant_department_members membership WHERE membership.tenant_id=$1 AND NOT EXISTS (
			SELECT 1 FROM desired WHERE (desired.department_id, desired.member_id)=(membership.department_id, membership.member_id))
	)
	INSERT INTO tenant_department_members (tenant_id, department_id, member_id)
	SELECT $1, department_id, member_id FROM desired ON CONFLICT (tenant_id,department_id,member_id) DO NOTHING`, tenantID, snapshot)
	return err
}

func rebuildOrganizationDepartmentAncestors(ctx context.Context, tx *sql.Tx, tenantID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_department_ancestors WHERE tenant_id=$1`, tenantID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `WITH RECURSIVE lineage(ancestor_id,descendant_id,depth) AS (
		SELECT id,id,1 FROM tenant_departments WHERE tenant_id=$1 AND active
		UNION ALL
		SELECT lineage.ancestor_id,child.id,lineage.depth+1 FROM lineage
		JOIN tenant_departments child ON (child.tenant_id,child.parent_id)=($1,lineage.descendant_id)
		WHERE child.active AND lineage.depth<$2
	)
	INSERT INTO tenant_department_ancestors (tenant_id,ancestor_id,descendant_id)
	SELECT $1,ancestor_id,descendant_id FROM lineage`, tenantID, maxOrganizationDepartmentDepth)
	return err
}
