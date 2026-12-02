package store

import (
	"context"
	"database/sql"
	"errors"
)

type PanoramaWorkloadTimelineDefaults struct {
	Scope                 string                               `json:"scope,omitempty"`
	TeamIDs               []string                             `json:"teamIds,omitempty"`
	MemberIDs             []string                             `json:"memberIds,omitempty"`
	IncludeDirectSubtasks bool                                 `json:"includeDirectSubtasks,omitempty"`
	IncludeUnscheduled    bool                                 `json:"includeUnscheduled,omitempty"`
	IncludeNodeTasks      bool                                 `json:"includeNodeTasks,omitempty"`
	OnlyScheduledMembers  bool                                 `json:"onlyScheduledMembers,omitempty"`
	NodeFilters           []PanoramaWorkloadTimelineNodeFilter `json:"nodeFilters,omitempty"`
	MemberSort            string                               `json:"memberSort,omitempty"`
}

func invalidPanoramaWorkloadTimelineDefaults() error {
	return invalid("invalid_panorama_workload_defaults", "请选择有效且当前可访问的工作量时间表默认设置、规划团队和成员")
}

func normalizePanoramaWorkloadViewDefaults(input *PanoramaWorkloadTimelineDefaults) (*PanoramaWorkloadTimelineDefaults, error) {
	if input == nil || (input.Scope == "" && input.TeamIDs == nil && input.MemberIDs == nil &&
		!input.IncludeDirectSubtasks && !input.IncludeUnscheduled && !input.IncludeNodeTasks && !input.OnlyScheduledMembers &&
		input.NodeFilters == nil && input.MemberSort == "") {
		return nil, nil
	}
	normalized := *input
	if err := normalizePanoramaWorkloadTimelinePreferences(&normalized); err != nil {
		return nil, invalidPanoramaWorkloadTimelineDefaults()
	}
	return &normalized, nil
}

func lockPanoramaWorkloadDefaultTeams(ctx context.Context, tx *sql.Tx, actor Principal,
	homeSpaceID string, defaults *PanoramaWorkloadTimelineDefaults,
) (bool, error) {
	if defaults == nil || len(defaults.TeamIDs) == 0 {
		return true, nil
	}
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT team.id::text FROM tenant_planning_teams team
		WHERE team.tenant_id=$1 AND team.id=ANY($4::text[]::uuid[]) AND `+planningTeamVisibleInSpaceSQL+`
		ORDER BY team.id FOR SHARE OF team`, actor.TenantID, homeSpaceID, actor.MemberID, defaults.TeamIDs)
	return len(ids) == len(defaults.TeamIDs), err
}

func panoramaWorkloadTimelineDefaultsAvailable(ctx context.Context, tx *sql.Tx, actor Principal,
	homeSpaceID string, projectIDs []string, defaults PanoramaWorkloadTimelineDefaults,
) (bool, error) {
	if len(defaults.TeamIDs) != 0 {
		if _, _, err := resolvePanoramaPlanningTeamMembers(ctx, tx, actor, homeSpaceID, nil, defaults.TeamIDs); err != nil {
			var issue *Error
			if errors.As(err, &issue) && issue.Code == "planning_team_unavailable" {
				return false, nil
			}
			return false, err
		}
	}
	if len(defaults.MemberIDs) == 0 {
		return true, nil
	}
	if len(projectIDs) == 0 {
		return false, nil
	}
	// Check discoverability through live source rosters. Do not test team
	// membership here: that would disclose someone's membership in a team
	// through a saved-settings validation response.
	var available int
	err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT participant.member_id)
		FROM active_projects project
		JOIN project_members participant ON (participant.tenant_id,participant.project_id)=(project.tenant_id,project.id)
		JOIN project_members viewer_project ON (viewer_project.tenant_id,viewer_project.project_id,viewer_project.member_id)=
			(project.tenant_id,project.id,$3)
		JOIN tenant_members member ON (member.tenant_id,member.id)=(participant.tenant_id,participant.member_id)
		WHERE project.tenant_id=$1 AND project.id=ANY($2::text[]) AND participant.member_id=ANY($4::text[])
			AND member.disabled_at IS NULL`,
		actor.TenantID, projectIDs, actor.MemberID, defaults.MemberIDs).Scan(&available)
	return available == len(defaults.MemberIDs), err
}

// panoramaReadableWorkloadDefaults is shared by discovery and pinning. A
// concealed or unusable saved preset has the same projection as no preset.
func panoramaReadableWorkloadDefaults(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) (bool, error) {
	defaults := view.WorkloadTimelineDefaults
	if defaults == nil {
		return false, nil
	}
	var projectIDs []string
	if len(defaults.MemberIDs) != 0 || len(defaults.NodeFilters) != 0 {
		sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, false)
		if err != nil {
			return false, err
		}
		if err := validatePanoramaWorkloadQuerySources(defaults.NodeFilters, sources, true); err != nil {
			return false, nil
		}
		projectIDs = panoramaWorkloadTimelineProjectIDs(sources)
	}
	return panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, actor, view.SpaceID, projectIDs, *defaults)
}
