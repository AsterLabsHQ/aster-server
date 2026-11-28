package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

type panoramaMetricActualTimeProject struct {
	access     recordAccess
	rowsByItem map[string][]int
}

// The input rows already passed the selected parent scope and the individual
// node or child visibility checks. Only an authorized team action can enrich them.
func loadPanoramaMetricActualTime(ctx context.Context, tx *sql.Tx, actor Principal, sources []panoramaQuerySource,
	rows []panoramaMetricObjectRow, dateRange *PanoramaMetricDateRange, byContributor bool,
) ([]panoramaMetricObjectRow, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	projects := make(map[string]*panoramaMetricActualTimeProject)
	for i := range rows {
		row := &rows[i]
		row.ActualMinutes = nil
		if !row.actualTimeEligible {
			continue
		}
		if row.SourceIndex < 0 || row.SourceIndex >= len(sources) || sources[row.SourceIndex].source.ProjectID != row.ProjectID {
			return nil, errors.New("panorama metric object has no authorized project source")
		}
		project := projects[row.ProjectID]
		if project == nil {
			project = &panoramaMetricActualTimeProject{access: sources[row.SourceIndex].access, rowsByItem: make(map[string][]int)}
			projects[row.ProjectID] = project
		}
		project.rowsByItem[row.RecordID] = append(project.rowsByItem[row.RecordID], i)
	}
	var startDate, endDate string
	if dateRange != nil {
		startDate, endDate = dateRange.StartDate, dateRange.EndDate
	}
	contributors := []panoramaMetricObjectRow{}
	for _, projectID := range slices.Sorted(maps.Keys(projects)) {
		project := projects[projectID]
		allowed, err := project.allowedRows(ctx)
		if err != nil {
			return nil, err
		}
		if len(allowed) == 0 {
			continue
		}
		remaining := maxPanoramaMetricObjects - len(contributors)
		totals, err := queryPanoramaMetricActualTime(ctx, tx, actor.TenantID, projectID, rows, allowed, startDate, endDate, byContributor, remaining)
		if err != nil {
			return nil, err
		}
		if byContributor && len(totals) > remaining {
			return nil, invalid("panorama_metric_contributor_limit", "全景指标的贡献人对象超过 5000 条，请缩小查询范围")
		}
		for _, total := range totals {
			if total.ordinal < 1 || total.ordinal > len(allowed) {
				return nil, errors.New("panorama metric totals do not match the authorized objects")
			}
			row := &rows[allowed[total.ordinal-1]]
			if !byContributor {
				row.ActualMinutes = &total.minutes
				continue
			}
			contributor := *row
			contributor.MemberID, contributor.EntryCount, contributor.ActualMinutes = total.memberID, &total.entries, &total.minutes
			contributor.EstimateMinutes, contributor.AllocatedMinutes = nil, nil
			contributor.PlannedStartDate, contributor.PlannedDueDate = "", ""
			contributors = append(contributors, contributor)
		}
	}
	if byContributor {
		return contributors, nil
	}
	return rows, nil
}

type panoramaMetricActualTimeRule struct {
	id       string
	action   recordActionAccess
	assignee bool
	roleIDs  []string
}

func (project panoramaMetricActualTimeProject) allowedRows(ctx context.Context) ([]int, error) {
	access := project.access
	rules, err := queryRows(ctx, access.tx, func(row scanner) (panoramaMetricActualTimeRule, error) {
		var item panoramaMetricActualTimeRule
		var policy, roles []byte
		err := row.Scan(&item.id, &item.action.creatorMemberID, &policy, &item.assignee, &roles)
		if err != nil {
			return item, err
		}
		if err := json.Unmarshal(policy, &item.action.policy.TeamWorkTime); err != nil {
			return item, err
		}
		return item, json.Unmarshal(roles, &item.roleIDs)
	}, `SELECT r.id, COALESCE(r.created_by_member_id,''), kind.action_policy->'teamWorkTime',
		EXISTS (SELECT 1 FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id)=(r.tenant_id,r.project_id,r.id,$4)), `+actorRecordActionRolesSQL+`
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND r.archived_at IS NULL
		AND jsonb_typeof(kind.action_policy->'teamWorkTime')='object'`,
		access.actor.TenantID, access.projectID, slices.Sorted(maps.Keys(project.rowsByItem)), access.memberID())
	if err != nil {
		return nil, err
	}
	// matchesGroups caches the active and project-scoped membership in access.
	matchGroups := func(ids []string) (bool, error) { return access.matchesGroups(ctx, ids, false) }
	var allowed []int
	memberID := access.memberID()
	for _, item := range rules {
		rule := item.action.policy.TeamWorkTime
		if rule == nil {
			continue
		}
		record := Record{RoleAssignments: make(map[string][]string, len(item.roleIDs))}
		for _, roleID := range item.roleIDs {
			record.RoleAssignments[roleID] = []string{memberID}
		}
		if item.assignee {
			record.AssigneeIDs = []string{memberID}
		}
		permitted, err := item.action.allowsActionWithGroups(access, record, rule, true, matchGroups)
		if err != nil {
			return nil, err
		}
		if permitted {
			allowed = append(allowed, project.rowsByItem[item.id]...)
		}
	}
	return allowed, nil
}

type panoramaMetricActualTimeTotal struct {
	ordinal  int
	memberID string
	minutes  int64
	entries  int64
}

func queryPanoramaMetricActualTime(ctx context.Context, tx *sql.Tx, tenantID, projectID string, rows []panoramaMetricObjectRow,
	allowed []int, startDate, endDate string, byContributor bool, remaining int,
) ([]panoramaMetricActualTimeTotal, error) {
	recordIDs, nodeIDs := make([]string, 0, len(allowed)), make([]string, 0, len(allowed))
	for _, index := range allowed {
		recordIDs, nodeIDs = append(recordIDs, rows[index].RecordID), append(nodeIDs, rows[index].NodeID)
	}
	projection, join, grouping := `picked.ordinal,''::text,COALESCE(sum(e.minutes),0),0::bigint`, "LEFT JOIN", " GROUP BY picked.ordinal"
	query := &recordQueryStatement{args: []any{tenantID, projectID, recordIDs, nodeIDs, startDate, endDate}}
	if byContributor {
		projection, join = `picked.ordinal,e.member_id,sum(e.minutes),count(*)`, "JOIN"
		grouping += ",e.member_id LIMIT " + query.bind(remaining+1)
	}
	statement := `WITH picked AS MATERIALIZED (
		SELECT * FROM unnest($3::uuid[],$4::text[]) WITH ORDINALITY AS object(record_id,node_id,ordinal)
	), current_pins AS MATERIALIZED (
		SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key,
			CASE WHEN selected.has_node THEN ` + recordWorkflowEpochForRecordSQL + ` END AS workflow_epoch
		FROM records r JOIN (SELECT record_id,bool_or(node_id <> '') AS has_node FROM picked GROUP BY record_id) selected
			ON selected.record_id=r.id
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.archived_at IS NULL
	)
	SELECT ` + projection + `
	FROM picked JOIN current_pins r ON r.id=picked.record_id
	` + join + ` work_time_entries e ON ` + workTimeEntryRecordMatch + ` AND e.node_id=picked.node_id AND e.voided_at IS NULL
		AND (picked.node_id='' OR (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=
			(r.flow_config_revision,r.type_id,r.flow_key,r.workflow_epoch))
		AND e.work_date >= COALESCE(NULLIF($5,'')::date,'-infinity'::date)
		AND e.work_date <= COALESCE(NULLIF($6,'')::date,'infinity'::date)` + grouping
	return queryRows(ctx, tx, func(row scanner) (panoramaMetricActualTimeTotal, error) {
		var value panoramaMetricActualTimeTotal
		err := row.Scan(&value.ordinal, &value.memberID, &value.minutes, &value.entries)
		return value, err
	}, statement, query.args...)
}
