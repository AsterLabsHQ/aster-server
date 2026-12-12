package planning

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

	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

// PlanningTeamSummary summarizes one tenant planning team without roster origins.
type PlanningTeamSummary struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Visibility string    `json:"visibility"`
	Active     bool      `json:"active"`
	Revision   int64     `json:"revision"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// PlanningTeam holds a tenant planning team and its explicit member, department, and space origins.
type PlanningTeam struct {
	PlanningTeamSummary
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds"`
	SpaceIDs      []string `json:"spaceIds"`
}

// CreatePlanningTeamInput creates a planning team.
type CreatePlanningTeamInput struct {
	Name          string   `json:"name"`
	Visibility    string   `json:"visibility"`
	MemberIDs     []string `json:"memberIds,omitempty"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
	SpaceIDs      []string `json:"spaceIds"`
}

// UpdatePlanningTeamInput updates a planning team at an expected revision.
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

const planningTeamVisibleInSpaceSQL = `team.active AND EXISTS (
	SELECT 1 FROM tenant_planning_team_spaces scope WHERE (scope.tenant_id,scope.team_id,scope.space_id)=(team.tenant_id,team.id,$2)
) AND (team.visibility='spaces' OR EXISTS (
	SELECT 1 FROM tenant_admins admin WHERE (admin.tenant_id,admin.member_id)=(team.tenant_id,$3)
) OR EXISTS (
	SELECT 1 FROM tenant_planning_team_effective_members roster WHERE (roster.tenant_id,roster.team_id,roster.member_id)=(team.tenant_id,team.id,$3)
))`

// ValidPlanningTeamID reports whether id is a canonical non-nil UUID string.
func ValidPlanningTeamID(id string) bool {
	value, err := uuid.Parse(id)
	return err == nil && value != uuid.Nil && value.String() == id
}

func planningTeamNotFound() error {
	return errs.NotFound("planning_team_not_found", "规划团队不存在或无法访问")
}

// PlanningTeams lists tenant planning teams for tenant management or space discovery.
func (s *Service) PlanningTeams(ctx context.Context, subject authz.Subject, spaceID string) ([]PlanningTeamSummary, error) {
	var teams []PlanningTeamSummary
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		var rows *sql.Rows
		var err error
		if spaceID == "" {
			if err := requireTenantManagementTx(ctx, tx, subject); err != nil {
				return err
			}
			rows, err = tx.QueryContext(ctx, `SELECT `+planningTeamColumns+`
				FROM tenant_planning_teams team
				WHERE team.tenant_id=$1
				ORDER BY team.name COLLATE "C",team.id`, subject.TenantID())
		} else {
			if err := requireSpaceReadTx(ctx, tx, subject, spaceID); err != nil {
				return err
			}
			rows, err = tx.QueryContext(ctx, `SELECT `+planningTeamColumns+`
				FROM tenant_planning_teams team
				WHERE team.tenant_id=$1 AND `+planningTeamVisibleInSpaceSQL+`
				ORDER BY team.name COLLATE "C",team.id`, subject.TenantID(), spaceID, subject.MemberID())
		}
		if err != nil {
			return err
		}
		teams, err = platformdb.ScanRows(rows, scanPlanningTeamSummary)
		return err
	})
	if err != nil {
		return nil, err
	}
	return sliceOrEmpty(teams), nil
}

// PlanningTeam returns the full roster origins of a single planning team to a tenant administrator.
func (s *Service) PlanningTeam(ctx context.Context, subject authz.Subject, teamID string) (PlanningTeam, error) {
	var team PlanningTeam
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagementTx(ctx, tx, subject); err != nil {
			return err
		}
		var err error
		team, err = loadPlanningTeamTx(ctx, tx, subject.TenantID(), teamID, false)
		return err
	})
	if err != nil {
		return PlanningTeam{}, err
	}
	return team, nil
}

// CreatePlanningTeam creates a tenant planning team and emits its creation audit event.
func (s *Service) CreatePlanningTeam(ctx context.Context, subject authz.Subject, requestID string, input CreatePlanningTeamInput) (PlanningTeam, error) {
	input, err := normalizePlanningTeamInput(input)
	if err != nil {
		return PlanningTeam{}, err
	}
	var created PlanningTeam
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagementWriteTx(ctx, tx, subject); err != nil {
			return err
		}
		if err := validatePlanningTeamReferencesTx(ctx, tx, subject.TenantID(), input, PlanningTeam{}); err != nil {
			return err
		}
		teamID, err := platformid.NewString()
		if err != nil {
			return err
		}
		summary, err := scanPlanningTeamSummary(tx.QueryRowContext(ctx, `INSERT INTO tenant_planning_teams AS team (tenant_id,id,name,visibility)
			VALUES ($1,$2::text::uuid,$3,$4) RETURNING `+planningTeamColumns,
			subject.TenantID(), teamID, input.Name, input.Visibility))
		if err != nil {
			return err
		}
		created, err = writePlanningTeamAssociationsAndEventTx(ctx, tx, subject, requestID, summary, input)
		return err
	})
	if err != nil {
		return PlanningTeam{}, err
	}
	return created, nil
}

// UpdatePlanningTeam updates a tenant planning team at an expected optimistic revision.
func (s *Service) UpdatePlanningTeam(ctx context.Context, subject authz.Subject, requestID, teamID string, input UpdatePlanningTeamInput) (PlanningTeam, error) {
	if input.Revision <= 0 {
		return PlanningTeam{}, errs.Invalid("invalid_planning_team", "请提供有效的规划团队修订号")
	}
	desired, err := normalizePlanningTeamInput(CreatePlanningTeamInput{
		Name:          input.Name,
		Visibility:    input.Visibility,
		MemberIDs:     input.MemberIDs,
		DepartmentIDs: input.DepartmentIDs,
		SpaceIDs:      input.SpaceIDs,
	})
	if err != nil {
		return PlanningTeam{}, err
	}
	var updated PlanningTeam
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagementWriteTx(ctx, tx, subject); err != nil {
			return err
		}
		current, err := loadPlanningTeamTx(ctx, tx, subject.TenantID(), teamID, true)
		if err != nil {
			return err
		}
		if input.Revision != current.Revision {
			return errs.Conflict("stale_planning_team_revision", "规划团队已更新，请刷新后重试")
		}
		if current.Name == desired.Name && current.Visibility == desired.Visibility && current.Active == input.Active &&
			slices.Equal(current.MemberIDs, desired.MemberIDs) && slices.Equal(current.DepartmentIDs, desired.DepartmentIDs) &&
			slices.Equal(current.SpaceIDs, desired.SpaceIDs) {
			updated = current
			return nil
		}
		if err := validatePlanningTeamReferencesTx(ctx, tx, subject.TenantID(), desired, current); err != nil {
			return err
		}
		summary, err := scanPlanningTeamSummary(tx.QueryRowContext(ctx, `UPDATE tenant_planning_teams AS team
			SET name=$3,visibility=$4,active=$5,revision=team.revision+1,updated_at=GREATEST(team.updated_at,clock_timestamp())
			WHERE (team.tenant_id,team.id)=($1,$2::text::uuid) RETURNING `+planningTeamColumns,
			subject.TenantID(), teamID, desired.Name, desired.Visibility, input.Active))
		if err != nil {
			return err
		}
		updated, err = writePlanningTeamAssociationsAndEventTx(ctx, tx, subject, requestID, summary, desired)
		return err
	})
	if err != nil {
		return PlanningTeam{}, err
	}
	return updated, nil
}

func scanPlanningTeamSummary(row platformdb.RowScanner) (PlanningTeamSummary, error) {
	var team PlanningTeamSummary
	err := scanPlanningTeam(row, &team)
	return team, err
}

func scanPlanningTeam(row platformdb.RowScanner, team *PlanningTeamSummary, extra ...any) error {
	fields := []any{&team.ID, &team.Name, &team.Visibility, &team.Active, &team.Revision, &team.CreatedAt, &team.UpdatedAt}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	team.CreatedAt, team.UpdatedAt = team.CreatedAt.UTC(), team.UpdatedAt.UTC()
	return nil
}

func loadPlanningTeamTx(ctx context.Context, tx *sql.Tx, tenantID, teamID string, write bool) (PlanningTeam, error) {
	var team PlanningTeam
	if !ValidPlanningTeamID(teamID) {
		return team, planningTeamNotFound()
	}
	if write {
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id::text FROM tenant_planning_teams WHERE (tenant_id,id)=($1,$2::text::uuid) FOR UPDATE`,
			tenantID, teamID).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return PlanningTeam{}, planningTeamNotFound()
			}
			return PlanningTeam{}, err
		}
	}
	var members, departments, spaces []byte
	err := scanPlanningTeam(tx.QueryRowContext(ctx, `SELECT `+planningTeamColumns+`,
		to_jsonb(ARRAY(SELECT member_id FROM tenant_planning_team_members WHERE (tenant_id,team_id)=(team.tenant_id,team.id) ORDER BY member_id COLLATE "C")),
		to_jsonb(ARRAY(SELECT department_id FROM tenant_planning_team_departments WHERE (tenant_id,team_id)=(team.tenant_id,team.id) ORDER BY department_id COLLATE "C")),
		to_jsonb(ARRAY(SELECT space_id FROM tenant_planning_team_spaces WHERE (tenant_id,team_id)=(team.tenant_id,team.id) ORDER BY space_id COLLATE "C"))
		FROM tenant_planning_teams team WHERE (team.tenant_id,team.id)=($1,$2::text::uuid)`, tenantID, teamID),
		&team.PlanningTeamSummary, &members, &departments, &spaces)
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
		return CreatePlanningTeamInput{}, errs.Invalid("invalid_planning_team", "规划团队名称须为 1 至 120 字，且须选择可见范围")
	}
	if !validDefinitionIDs(input.MemberIDs, 1000) || len(input.MemberIDs)+len(input.DepartmentIDs) == 0 {
		return CreatePlanningTeamInput{}, errs.Invalid("invalid_planning_team_members", "规划团队须选择成员或部门，成员标识最多 1000 个且不可重复")
	}
	if !validDefinitionIDs(input.DepartmentIDs, 1000) || slices.ContainsFunc(input.DepartmentIDs, func(id string) bool { return !ValidPlanningTeamID(id) }) {
		return CreatePlanningTeamInput{}, errs.Invalid("invalid_planning_team_departments", "请选择有效且不重复的部门标识，最多 1000 个")
	}
	if len(input.SpaceIDs) == 0 || !validDefinitionIDs(input.SpaceIDs, 1000) {
		return CreatePlanningTeamInput{}, errs.Invalid("invalid_planning_team_spaces", "请选择 1 至 1000 个有效且不重复的空间标识")
	}
	for _, values := range []*[]string{&input.MemberIDs, &input.DepartmentIDs, &input.SpaceIDs} {
		*values = sliceOrEmpty(slices.Clone(*values))
		slices.Sort(*values)
	}
	return input, nil
}

func validatePlanningTeamReferencesTx(ctx context.Context, tx *sql.Tx, tenantID string, desired CreatePlanningTeamInput, current PlanningTeam) error {
	members := sortedDifference(desired.MemberIDs, current.MemberIDs)
	departments := sortedDifference(desired.DepartmentIDs, current.DepartmentIDs)
	spaces := sortedDifference(desired.SpaceIDs, current.SpaceIDs)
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
		return errs.Invalid("invalid_planning_team_members", "新增成员须为当前租户的已启用成员")
	}
	if departmentCount != len(departments) {
		return errs.Invalid("invalid_planning_team_departments", "新增部门须为当前租户的已启用部门")
	}
	if spaceCount != len(spaces) {
		return errs.Invalid("invalid_planning_team_spaces", "新增范围须为当前租户的有效空间")
	}
	return nil
}

func writePlanningTeamAssociationsAndEventTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID string, summary PlanningTeamSummary, desired CreatePlanningTeamInput) (PlanningTeam, error) {
	tenantID := subject.TenantID()
	team := PlanningTeam{
		PlanningTeamSummary: summary,
		MemberIDs:           desired.MemberIDs,
		DepartmentIDs:       desired.DepartmentIDs,
		SpaceIDs:            desired.SpaceIDs,
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_planning_team_members
		WHERE (tenant_id,team_id)=($1,$2::text::uuid) AND NOT (member_id=ANY($3::text[]))`,
		tenantID, team.ID, team.MemberIDs); err != nil {
		return PlanningTeam{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_planning_team_members (tenant_id,team_id,member_id)
		SELECT $1,$2::text::uuid,entry.id FROM unnest($3::text[]) entry(id) ON CONFLICT DO NOTHING`,
		tenantID, team.ID, team.MemberIDs); err != nil {
		return PlanningTeam{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_planning_team_departments
		WHERE (tenant_id,team_id)=($1,$2::text::uuid) AND NOT (department_id=ANY($3::text[]))`,
		tenantID, team.ID, team.DepartmentIDs); err != nil {
		return PlanningTeam{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_planning_team_departments (tenant_id,team_id,department_id)
		SELECT $1,$2::text::uuid,entry.id FROM unnest($3::text[]) entry(id) ON CONFLICT DO NOTHING`,
		tenantID, team.ID, team.DepartmentIDs); err != nil {
		return PlanningTeam{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_planning_team_spaces
		WHERE (tenant_id,team_id)=($1,$2::text::uuid) AND NOT (space_id=ANY($3::text[]))`,
		tenantID, team.ID, team.SpaceIDs); err != nil {
		return PlanningTeam{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_planning_team_spaces (tenant_id,team_id,space_id)
		SELECT $1,$2::text::uuid,entry.id FROM unnest($3::text[]) entry(id) ON CONFLICT DO NOTHING`,
		tenantID, team.ID, team.SpaceIDs); err != nil {
		return PlanningTeam{}, err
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
		VALUES ($1,$2::text::uuid,$3,$4,$5,$6,$7::jsonb)`,
		tenantID, team.ID, team.Revision, subject.MemberID(), requestID, eventType, string(snapshot)); err != nil {
		return PlanningTeam{}, err
	}
	return team, nil
}
