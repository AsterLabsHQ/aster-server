package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type PlanningTeamSummary struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Visibility string    `json:"visibility"`
	Active     bool      `json:"active"`
	Revision   int64     `json:"revision"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type PlanningTeam struct {
	PlanningTeamSummary
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds"`
	SpaceIDs      []string `json:"spaceIds"`
}

type CreatePlanningTeamInput struct {
	Name          string   `json:"name"`
	Visibility    string   `json:"visibility"`
	MemberIDs     []string `json:"memberIds,omitempty"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
	SpaceIDs      []string `json:"spaceIds"`
}

type UpdatePlanningTeamInput struct {
	Name          string   `json:"name"`
	Visibility    string   `json:"visibility"`
	MemberIDs     []string `json:"memberIds,omitempty"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
	SpaceIDs      []string `json:"spaceIds"`
	Active        bool     `json:"active"`
	Revision      int64    `json:"revision"`
}

const planningTeamColumns = `team.id::text,team.name,team.visibility,team.active,team.revision,team.created_at,team.updated_at`

// The caller's live access to the space is established before this predicate.
// Both discovery and saved chart execution use the same visibility decision.
const planningTeamVisibleInSpaceSQL = `team.active AND EXISTS (
	SELECT 1 FROM tenant_planning_team_spaces scope WHERE (scope.tenant_id,scope.team_id,scope.space_id)=(team.tenant_id,team.id,$2)
) AND (team.visibility='spaces' OR EXISTS (
	SELECT 1 FROM tenant_admins admin WHERE (admin.tenant_id,admin.member_id)=(team.tenant_id,$3)
) OR EXISTS (
	SELECT 1 FROM tenant_planning_team_effective_members roster WHERE (roster.tenant_id,roster.team_id,roster.member_id)=(team.tenant_id,team.id,$3)
))`

func (s *Store) PlanningTeams(ctx context.Context, actor Principal, spaceID string) ([]PlanningTeamSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	statement := `SELECT ` + planningTeamColumns + ` FROM tenant_planning_teams team WHERE team.tenant_id=$1`
	args := []any{actor.TenantID}
	if spaceID == "" {
		if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
			return nil, err
		}
	} else {
		if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		statement += ` AND ` + planningTeamVisibleInSpaceSQL
		args = append(args, spaceID, actor.MemberID)
	}
	teams, err := queryRows(ctx, tx, scanPlanningTeamSummary, statement+` ORDER BY team.name COLLATE "C",team.id`, args...)
	if err != nil {
		return nil, err
	}
	return sliceOrEmpty(teams), tx.Commit()
}

func (s *Store) PlanningTeam(ctx context.Context, actor Principal, teamID string) (PlanningTeam, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PlanningTeam{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return PlanningTeam{}, err
	}
	team, err := loadPlanningTeam(ctx, tx, actor.TenantID, teamID, false)
	if err != nil {
		return PlanningTeam{}, err
	}
	return team, tx.Commit()
}

func (s *Store) CreatePlanningTeam(ctx context.Context, actor Principal, input CreatePlanningTeamInput) (PlanningTeam, error) {
	input, err := normalizePlanningTeamInput(input)
	if err != nil {
		return PlanningTeam{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PlanningTeam{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return PlanningTeam{}, err
	}
	if err := validatePlanningTeamReferences(ctx, tx, actor.TenantID, input, PlanningTeam{}); err != nil {
		return PlanningTeam{}, err
	}
	teamID, err := newSystemID()
	if err != nil {
		return PlanningTeam{}, err
	}
	summary, err := scanPlanningTeamSummary(tx.QueryRowContext(ctx, `INSERT INTO tenant_planning_teams AS team (tenant_id,id,name,visibility)
		VALUES ($1,$2::text::uuid,$3,$4) RETURNING `+planningTeamColumns, actor.TenantID, teamID, input.Name, input.Visibility))
	if err != nil {
		return PlanningTeam{}, err
	}
	return commitPlanningTeam(ctx, tx, actor, summary, input)
}

func (s *Store) UpdatePlanningTeam(ctx context.Context, actor Principal, teamID string, input UpdatePlanningTeamInput) (PlanningTeam, error) {
	if input.Revision <= 0 {
		return PlanningTeam{}, invalid("invalid_planning_team", "请提供有效的规划团队修订号")
	}
	desired, err := normalizePlanningTeamInput(CreatePlanningTeamInput{
		Name: input.Name, Visibility: input.Visibility, MemberIDs: input.MemberIDs, DepartmentIDs: input.DepartmentIDs, SpaceIDs: input.SpaceIDs,
	})
	if err != nil {
		return PlanningTeam{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PlanningTeam{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return PlanningTeam{}, err
	}
	current, err := loadPlanningTeam(ctx, tx, actor.TenantID, teamID, true)
	if err != nil {
		return PlanningTeam{}, err
	}
	if input.Revision != current.Revision {
		return PlanningTeam{}, conflict("stale_planning_team_revision", "规划团队已更新，请刷新后重试")
	}
	if current.Name == desired.Name && current.Visibility == desired.Visibility && current.Active == input.Active &&
		slices.Equal(current.MemberIDs, desired.MemberIDs) && slices.Equal(current.DepartmentIDs, desired.DepartmentIDs) &&
		slices.Equal(current.SpaceIDs, desired.SpaceIDs) {
		return current, tx.Commit()
	}
	if err := validatePlanningTeamReferences(ctx, tx, actor.TenantID, desired, current); err != nil {
		return PlanningTeam{}, err
	}
	summary, err := scanPlanningTeamSummary(tx.QueryRowContext(ctx, `UPDATE tenant_planning_teams AS team
		SET name=$3,visibility=$4,active=$5,revision=team.revision+1,updated_at=GREATEST(team.updated_at,clock_timestamp())
		WHERE (team.tenant_id,team.id)=($1,$2::text::uuid) RETURNING `+planningTeamColumns,
		actor.TenantID, teamID, desired.Name, desired.Visibility, input.Active))
	if err != nil {
		return PlanningTeam{}, err
	}
	return commitPlanningTeam(ctx, tx, actor, summary, desired)
}

func scanPlanningTeamSummary(row scanner) (PlanningTeamSummary, error) {
	var team PlanningTeamSummary
	err := scanPlanningTeam(row, &team)
	return team, err
}

func scanPlanningTeam(row scanner, team *PlanningTeamSummary, extra ...any) error {
	fields := []any{&team.ID, &team.Name, &team.Visibility, &team.Active, &team.Revision, &team.CreatedAt, &team.UpdatedAt}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	team.CreatedAt, team.UpdatedAt = team.CreatedAt.UTC(), team.UpdatedAt.UTC()
	return nil
}

func loadPlanningTeam(ctx context.Context, tx *sql.Tx, tenantID, teamID string, write bool) (PlanningTeam, error) {
	var team PlanningTeam
	if !validPlanningTeamID(teamID) {
		return team, planningTeamNotFound()
	}
	statement := `SELECT ` + planningTeamColumns + `,
		to_jsonb(ARRAY(SELECT member_id FROM tenant_planning_team_members WHERE (tenant_id,team_id)=(team.tenant_id,team.id) ORDER BY member_id COLLATE "C")),
		to_jsonb(ARRAY(SELECT department_id FROM tenant_planning_team_departments WHERE (tenant_id,team_id)=(team.tenant_id,team.id) ORDER BY department_id COLLATE "C")),
		to_jsonb(ARRAY(SELECT space_id FROM tenant_planning_team_spaces WHERE (tenant_id,team_id)=(team.tenant_id,team.id) ORDER BY space_id COLLATE "C"))
		FROM tenant_planning_teams team WHERE (team.tenant_id,team.id)=($1,$2::text::uuid)`
	// Lock the team before reading its association rows. A writer can wait
	// behind a concurrent update, which changed those rows in its transaction.
	if write {
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id::text FROM tenant_planning_teams WHERE (tenant_id,id)=($1,$2::text::uuid) FOR UPDATE`, tenantID, teamID).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return PlanningTeam{}, planningTeamNotFound()
			}
			return PlanningTeam{}, err
		}
	}
	var members, departments, spaces []byte
	err := scanPlanningTeam(tx.QueryRowContext(ctx, statement, tenantID, teamID), &team.PlanningTeamSummary, &members, &departments, &spaces)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanningTeam{}, planningTeamNotFound()
	}
	if err != nil {
		return PlanningTeam{}, err
	}
	for _, association := range []struct {
		raw []byte
		ids *[]string
	}{{members, &team.MemberIDs}, {departments, &team.DepartmentIDs}, {spaces, &team.SpaceIDs}} {
		if err := json.Unmarshal(association.raw, association.ids); err != nil {
			return PlanningTeam{}, err
		}
	}
	return team, nil
}

func normalizePlanningTeamInput(input CreatePlanningTeamInput) (CreatePlanningTeamInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !utf8.ValidString(input.Name) || !configText(input.Name, 120) || (input.Visibility != "spaces" && input.Visibility != "members") {
		return CreatePlanningTeamInput{}, invalid("invalid_planning_team", "规划团队名称须为 1 至 120 字，且须选择可见范围")
	}
	if !validDefinitionIDs(input.MemberIDs, 1000) || len(input.MemberIDs)+len(input.DepartmentIDs) == 0 {
		return CreatePlanningTeamInput{}, invalid("invalid_planning_team_members", "规划团队须选择成员或部门，成员标识最多 1000 个且不可重复")
	}
	if !validDefinitionIDs(input.DepartmentIDs, 1000) || slices.ContainsFunc(input.DepartmentIDs, func(id string) bool { return !validPlanningTeamID(id) }) {
		return CreatePlanningTeamInput{}, invalid("invalid_planning_team_departments", "请选择有效且不重复的部门标识，最多 1000 个")
	}
	if len(input.SpaceIDs) == 0 || !validDefinitionIDs(input.SpaceIDs, 1000) {
		return CreatePlanningTeamInput{}, invalid("invalid_planning_team_spaces", "请选择 1 至 1000 个有效且不重复的空间标识")
	}
	for _, values := range []*[]string{&input.MemberIDs, &input.DepartmentIDs, &input.SpaceIDs} {
		*values = sliceOrEmpty(slices.Clone(*values))
		slices.Sort(*values)
	}
	return input, nil
}

func validPlanningTeamID(id string) bool {
	value, err := uuid.Parse(id)
	return err == nil && value != uuid.Nil && value.String() == id
}

func planningTeamNotFound() error {
	return missing("planning_team_not_found", "规划团队不存在或无法访问")
}

func validatePlanningTeamReferences(ctx context.Context, tx *sql.Tx, tenantID string, desired CreatePlanningTeamInput, current PlanningTeam) error {
	// Existing disabled origins remain authored. Only new references must be
	// active, and live projections omit disabled members and departments.
	members := permissionGroupDifference(desired.MemberIDs, current.MemberIDs)
	departments := permissionGroupDifference(desired.DepartmentIDs, current.DepartmentIDs)
	spaces := permissionGroupDifference(desired.SpaceIDs, current.SpaceIDs)
	var memberCount, departmentCount, spaceCount int
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM tenant_members WHERE tenant_id=$1 AND id=ANY($2::text[]) AND disabled_at IS NULL),
		(SELECT count(*) FROM tenant_departments WHERE tenant_id=$1 AND id=ANY($3::text[]) AND active),
		(SELECT count(*) FROM active_spaces WHERE tenant_id=$1 AND id=ANY($4::text[]))`,
		tenantID, members, departments, spaces).Scan(&memberCount, &departmentCount, &spaceCount)
	if err != nil {
		return err
	}
	if memberCount != len(members) {
		return invalid("invalid_planning_team_members", "新增成员须为当前租户的已启用成员")
	}
	if departmentCount != len(departments) {
		return invalid("invalid_planning_team_departments", "新增部门须为当前租户的已启用部门")
	}
	if spaceCount != len(spaces) {
		return invalid("invalid_planning_team_spaces", "新增范围须为当前租户的有效空间")
	}
	return nil
}

func commitPlanningTeam(ctx context.Context, tx *sql.Tx, actor Principal, summary PlanningTeamSummary, desired CreatePlanningTeamInput) (PlanningTeam, error) {
	team := PlanningTeam{PlanningTeamSummary: summary, MemberIDs: desired.MemberIDs, DepartmentIDs: desired.DepartmentIDs, SpaceIDs: desired.SpaceIDs}
	for _, mapping := range []struct {
		table, column string
		ids           []string
	}{
		{"tenant_planning_team_members", "member_id", team.MemberIDs},
		{"tenant_planning_team_departments", "department_id", team.DepartmentIDs},
		{"tenant_planning_team_spaces", "space_id", team.SpaceIDs},
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+mapping.table+` WHERE (tenant_id,team_id)=($1,$2::text::uuid)
			AND NOT (`+mapping.column+`=ANY($3::text[]))`, actor.TenantID, team.ID, mapping.ids); err != nil {
			return PlanningTeam{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+mapping.table+` (tenant_id,team_id,`+mapping.column+`)
			SELECT $1,$2::text::uuid,entry.id FROM unnest($3::text[]) entry(id) ON CONFLICT DO NOTHING`, actor.TenantID, team.ID, mapping.ids); err != nil {
			return PlanningTeam{}, err
		}
	}
	snapshot, err := json.Marshal(team)
	if err != nil {
		return PlanningTeam{}, err
	}
	eventType := "tenant.planning_team_updated"
	if team.Revision == 1 {
		eventType = "tenant.planning_team_created"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_planning_team_events
		(tenant_id,team_id,revision,actor_member_id,request_id,event_type,after_state)
		VALUES ($1,$2::text::uuid,$3,$4,$5,$6,$7::jsonb)`, actor.TenantID, team.ID, team.Revision, actor.MemberID, actor.RequestID, eventType, string(snapshot)); err != nil {
		return PlanningTeam{}, err
	}
	if err := tx.Commit(); err != nil {
		return PlanningTeam{}, err
	}
	return team, nil
}
