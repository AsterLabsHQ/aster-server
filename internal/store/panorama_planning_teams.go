package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"ones.local/backend/internal/platform/validate"
)

const planningTeamVisibleInSpaceSQL = `team.active AND EXISTS (
	SELECT 1 FROM tenant_planning_team_spaces scope WHERE (scope.tenant_id,scope.team_id,scope.space_id)=(team.tenant_id,team.id,$2)
) AND (team.visibility='spaces' OR EXISTS (
	SELECT 1 FROM tenant_admins admin WHERE (admin.tenant_id,admin.member_id)=(team.tenant_id,$3)
) OR EXISTS (
	SELECT 1 FROM tenant_planning_team_effective_members roster WHERE (roster.tenant_id,roster.team_id,roster.member_id)=(team.tenant_id,team.id,$3)
))`

func validPlanningTeamID(id string) bool {
	value, err := uuid.Parse(id)
	return err == nil && value != uuid.Nil && value.String() == id
}

func planningTeamUnavailable() error {
	return missing("planning_team_unavailable", "部分规划团队不可用或无法访问")
}

func resolvePanoramaPlanningTeamMembers(ctx context.Context, tx *sql.Tx, actor Principal,
	homeSpaceID string, projectIDs, teamIDs []string,
) (map[string]map[string]bool, string, error) {
	if len(teamIDs) == 0 {
		return nil, "", nil
	}
	if actor.IsApplication() {
		return nil, "", applicationOperationForbidden()
	}
	if !validate.ValidDefinitionIDs(teamIDs, 20) || slices.ContainsFunc(teamIDs, func(id string) bool { return !validPlanningTeamID(id) }) || homeSpaceID == "" {
		return nil, "", planningTeamUnavailable()
	}
	if _, err := spaceAccess(ctx, tx, actor, homeSpaceID, false); err != nil {
		var denied *Error
		if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
			return nil, "", planningTeamUnavailable()
		}
		return nil, "", err
	}
	salts, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var salt string
		err := row.Scan(&salt)
		return salt, err
	}, `SELECT team.cursor_salt::text FROM tenant_planning_teams team
		WHERE team.tenant_id=$1 AND team.id=ANY($4::text[]::uuid[]) AND `+planningTeamVisibleInSpaceSQL+` ORDER BY team.id`,
		actor.TenantID, homeSpaceID, actor.MemberID, teamIDs)
	if err != nil {
		return nil, "", err
	}
	if len(salts) != len(teamIDs) {
		return nil, "", planningTeamUnavailable()
	}
	roster := make(map[string]map[string]bool)
	if len(projectIDs) != 0 {
		if err := loadPanoramaPlanningTeamRoster(ctx, tx, actor, projectIDs, teamIDs, roster); err != nil {
			return nil, "", err
		}
	}
	canonical := make(map[string][]string, len(roster))
	for projectID, members := range roster {
		canonical[projectID] = slices.Sorted(maps.Keys(members))
	}
	snapshot, err := json.Marshal(canonical)
	if err != nil {
		return nil, "", err
	}
	// Cursor state is visible to clients. Key it with private team salts so
	// callers cannot test guesses about members absent from the report.
	digest := hmac.New(sha256.New, []byte(strings.Join(salts, "")))
	_, _ = digest.Write(snapshot)
	return roster, hex.EncodeToString(digest.Sum(nil)), nil
}

func loadPanoramaPlanningTeamRoster(ctx context.Context, tx *sql.Tx, actor Principal, projectIDs, teamIDs []string,
	roster map[string]map[string]bool,
) error {
	// Team links and rosters only narrow an already readable project's scope.
	// Neither a link nor tenant administration confers source access.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT project.id,roster.member_id
		FROM active_projects project
		JOIN project_members viewer ON (viewer.tenant_id,viewer.project_id,viewer.member_id)=(project.tenant_id,project.id,$4)
		JOIN space_effective_members space_viewer ON (space_viewer.tenant_id,space_viewer.space_id,space_viewer.member_id)
			=(project.tenant_id,project.space_id,$4)
		JOIN tenant_planning_team_spaces scope ON (scope.tenant_id,scope.space_id)=(project.tenant_id,project.space_id)
		JOIN tenant_planning_team_effective_members roster ON (roster.tenant_id,roster.team_id)=(scope.tenant_id,scope.team_id)
		JOIN project_members participant ON (participant.tenant_id,participant.project_id,participant.member_id)
			=(project.tenant_id,project.id,roster.member_id)
		WHERE project.tenant_id=$1 AND project.id=ANY($2::text[]) AND scope.team_id=ANY($3::text[]::uuid[])`,
		actor.TenantID, projectIDs, teamIDs, actor.MemberID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var projectID, memberID string
		if err := rows.Scan(&projectID, &memberID); err != nil {
			return err
		}
		members := roster[projectID]
		if members == nil {
			members = make(map[string]bool)
			roster[projectID] = members
		}
		members[memberID] = true
	}
	return rows.Err()
}
