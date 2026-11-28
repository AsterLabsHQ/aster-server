package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

func loadPanoramaRecordWorkloads(ctx context.Context, tx *sql.Tx, actor Principal, sources []panoramaQuerySource,
	parentsBySource [][]panoramaMetricObjectRow, team, includeDirectSubtasks bool, teamMembers panoramaWorkloadTeamScope, includeBlank bool,
) ([]panoramaMetricObjectRow, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	rows := []panoramaMetricObjectRow{}
	onlyMember := actor.MemberID
	if team {
		onlyMember = ""
	}
	for index, source := range sources {
		parents := parentsBySource[index]
		if len(parents) == 0 || (!source.isTask && (source.overallSchedule == nil || len(source.overallSchedule.RoleIDs) == 0)) ||
			(team && !source.teamWorkloadEnabled) {
			continue
		}
		byID := indexBy(parents, func(parent panoramaMetricObjectRow) string { return parent.RecordID })
		schedules, err := loadPanoramaRecordWorkloadSchedules(ctx, tx, source, slices.Sorted(maps.Keys(byID)), team, includeBlank)
		if err != nil {
			return nil, err
		}
		if len(schedules) == 0 {
			continue
		}
		var roleIDs []string
		if !source.isTask {
			roleIDs = source.overallSchedule.RoleIDs
		}
		rows, err = appendPanoramaRecordWorkloadRows(ctx, tx, source.access, roleIDs, byID, schedules, onlyMember,
			teamMembers.forProject(source.access.projectID), rows)
		if err != nil {
			return nil, err
		}
	}
	if includeDirectSubtasks {
		return appendPanoramaDirectSubtaskWorkloads(ctx, tx, sources, parentsBySource, team, onlyMember, teamMembers, includeBlank, rows)
	}
	return rows, nil
}

const panoramaTaskWorkloadScheduleSQL = `COALESCE(to_char(r.planned_start_date,'YYYY-MM-DD'),''),
	COALESCE(to_char(r.planned_due_date,'YYYY-MM-DD'),''),r.estimate_minutes,NULL::jsonb`

const panoramaTaskWorkloadScheduleBlankSQL = `(r.planned_start_date IS NULL AND r.planned_due_date IS NULL AND r.estimate_minutes IS NULL)`

func panoramaRecordWorkloadOpenStatusSQL(query *recordQueryStatement) string {
	defaults, _ := json.Marshal(defaultWorkflow().Statuses)
	return `EXISTS (SELECT 1 FROM project_config_revisions config
		LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(` + pinnedRecordStatusesSQL(query.bind(string(defaults))) + `) AS status_definition
		WHERE (config.tenant_id,config.project_id,config.revision)=(r.tenant_id,r.project_id,r.config_revision)
			AND status_definition->>'id'=r.status AND status_definition->>'category' IN ('todo','in_progress'))`
}

// Any persisted binding for this task identity prevents a second attribution
// here, even when its owner's workflow epoch has changed.
const panoramaTaskWorkloadUnboundSQL = `NOT EXISTS (SELECT 1 FROM record_node_task_bindings binding
	WHERE (binding.tenant_id,binding.project_id,binding.task_id)=(r.tenant_id,r.project_id,r.id))`

const panoramaTeamWorkloadEnabledSQL = `jsonb_typeof(kind.action_policy->'teamWorkload')='object'`

func panoramaRecordWorkloadActionSQL(team bool) string {
	if !team {
		return `,NULL::jsonb,''::text,false,'[]'::jsonb`
	}
	return `,kind.action_policy->'teamWorkload',COALESCE(r.created_by_member_id,''),
		EXISTS (SELECT 1 FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id)=(r.tenant_id,r.project_id,r.id,$4)),` + actorRecordActionRolesSQL
}

type panoramaWorkloadSchedule struct {
	Schedule
	unscheduled bool
}

type panoramaRecordWorkloadSchedule struct {
	id             string
	schedule       panoramaWorkloadSchedule
	rawRange       []byte
	teamRule       *WorkItemActionRule
	teamAction     recordActionAccess
	callerAssignee bool
	callerRoleIDs  []string
}

func loadPanoramaRecordWorkloadSchedules(ctx context.Context, tx *sql.Tx, source panoramaQuerySource, recordIDs []string, team, includeBlank bool) (map[string]panoramaWorkloadSchedule, error) {
	access := source.access
	query := &recordQueryStatement{args: []any{access.actor.TenantID, access.projectID, recordIDs, access.memberID(), access.admin, source.source.TypeID}}
	joins := ` FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)`
	predicates := []string{`(r.tenant_id,r.project_id,r.type_id)=($1,$2,$6)`, `r.id=ANY($3::uuid[])`, `r.archived_at IS NULL`}
	var projection, blankValues string
	if source.isTask {
		projection = panoramaTaskWorkloadScheduleSQL
		blankValues = panoramaTaskWorkloadScheduleBlankSQL
		joins += ` JOIN tasks task ON (task.tenant_id,task.project_id,task.id)=(r.tenant_id,r.project_id,r.id)`
		predicates = append(predicates, `kind.is_task`, panoramaTaskWorkloadUnboundSQL)
	} else {
		definition := source.overallSchedule
		joins += ` JOIN field_defs date_field ON (date_field.tenant_id,date_field.project_id,date_field.type_id,date_field.id,date_field.kind)
			=(r.tenant_id,r.project_id,r.type_id,` + query.bind(definition.DateRangeFieldID) + `,'date_range')
			JOIN field_defs estimate_field ON (estimate_field.tenant_id,estimate_field.project_id,estimate_field.type_id,estimate_field.id,estimate_field.kind)
			=(r.tenant_id,r.project_id,r.type_id,` + query.bind(definition.EstimateFieldID) + `,'number')
			CROSS JOIN LATERAL (SELECT CASE WHEN jsonb_typeof(r.attributes->estimate_field.id)='number'
				THEN (r.attributes->>estimate_field.id)::numeric END AS minutes) estimate`
		projection = `''::text,''::text,CASE WHEN estimate.minutes BETWEEN 0 AND 525600 AND trunc(estimate.minutes)=estimate.minutes
			THEN estimate.minutes::integer END,r.attributes->date_field.id`
		blankValues = `COALESCE(r.attributes->date_field.id,'null'::jsonb)='null'::jsonb
			AND COALESCE(r.attributes->estimate_field.id,'null'::jsonb)='null'::jsonb`
		// Both current field definitions must be readable, even if the item
		// has not yet populated either value.
		predicates = append(predicates, `NOT kind.is_task`, recordFieldReadableSQL("r", "date_field", "$4", "$5"),
			recordFieldReadableSQL("r", "estimate_field", "$4", "$5"), `NOT EXISTS (SELECT 1 FROM project_record_flows flow
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key) AND jsonb_typeof(flow.snapshot->'nodeFlow')='object')`)
	}
	if team {
		predicates = append(predicates, panoramaTeamWorkloadEnabledSQL)
	}
	unscheduled := `false`
	if includeBlank {
		// An invalid or out-of-range stored value cannot masquerade as an
		// empty schedule just because projection omits its parsed result.
		unscheduled = `(` + blankValues + ` AND ` + panoramaRecordWorkloadOpenStatusSQL(query) + `)`
	}
	// Load the schedule only within the caller's current record visibility.
	predicates = append(predicates, recordVisibilitySQL("r", "$4", "$5"))
	statement := `SELECT r.id,` + projection + `,` + unscheduled + panoramaRecordWorkloadActionSQL(team) + joins + ` WHERE ` + strings.Join(predicates, ` AND `)
	candidates, err := queryRows(ctx, tx, func(row scanner) (panoramaRecordWorkloadSchedule, error) {
		return scanPanoramaRecordWorkloadSchedule(row)
	}, statement, query.args...)
	if err != nil {
		return nil, err
	}
	schedules := make(map[string]panoramaWorkloadSchedule, len(candidates))
	for _, candidate := range candidates {
		if team {
			allowed, err := candidate.allowsTeamWorkload(ctx, access)
			if err != nil {
				return nil, err
			}
			if !allowed {
				continue
			}
		}
		schedule := candidate.schedule
		if len(candidate.rawRange) != 0 {
			if dates, err := parseFieldDateRange(candidate.rawRange); err == nil {
				schedule.StartDate, schedule.DueDate = dates.StartDate, dates.EndDate
			}
		}
		if schedule.unscheduled || nonemptyDynamicSchedule(schedule.Schedule) != nil {
			schedules[candidate.id] = schedule
		}
	}
	return schedules, nil
}

func scanPanoramaRecordWorkloadSchedule(row scanner, prefix ...any) (panoramaRecordWorkloadSchedule, error) {
	var item panoramaRecordWorkloadSchedule
	var rule, roles []byte
	if err := row.Scan(append(prefix, &item.id, &item.schedule.StartDate, &item.schedule.DueDate, &item.schedule.EstimateMinutes, &item.rawRange,
		&item.schedule.unscheduled, &rule, &item.teamAction.creatorMemberID, &item.callerAssignee, &roles)...); err != nil {
		return item, err
	}
	if len(rule) == 0 {
		return item, nil
	}
	if err := json.Unmarshal(rule, &item.teamRule); err != nil {
		return item, err
	}
	return item, json.Unmarshal(roles, &item.callerRoleIDs)
}

func (item panoramaRecordWorkloadSchedule) allowsTeamWorkload(ctx context.Context, access recordAccess) (bool, error) {
	if item.teamRule == nil {
		return false, nil
	}
	memberID := access.memberID()
	record := Record{RoleAssignments: make(map[string][]string, len(item.callerRoleIDs))}
	for _, roleID := range item.callerRoleIDs {
		record.RoleAssignments[roleID] = []string{memberID}
	}
	if item.callerAssignee {
		record.AssigneeIDs = []string{memberID}
	}
	return item.teamAction.allowsActionWithGroups(access, record, item.teamRule, true, func(groups []string) (bool, error) {
		return access.matchesGroups(ctx, groups, false)
	})
}

func appendPanoramaRecordWorkloadRows(ctx context.Context, tx *sql.Tx, access recordAccess, roleIDs []string, items map[string]panoramaMetricObjectRow,
	schedules map[string]panoramaWorkloadSchedule, onlyMember string, teamMembers panoramaWorkloadMembers, result []panoramaMetricObjectRow,
) ([]panoramaMetricObjectRow, error) {
	query := &recordQueryStatement{args: []any{access.actor.TenantID, access.projectID, slices.Sorted(maps.Keys(schedules))}}
	table, roleColumn, grouping, scope := `record_assignees`, `''::text`, `a.record_id`, ""
	if len(roleIDs) != 0 {
		table, roleColumn, grouping = `record_role_assignments`, `a.role_id`, `a.record_id,a.role_id`
		scope = ` AND a.role_id=ANY(` + query.bind(roleIDs) + `::text[])
			AND NOT COALESCE(r.inactive_role_ids ? a.role_id,false)`
	}
	assignments, err := tx.QueryContext(ctx, `SELECT a.record_id,`+roleColumn+`,jsonb_agg(a.member_id ORDER BY a.member_id COLLATE "C")
		FROM `+table+` a
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(a.tenant_id,a.project_id,a.record_id)
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
		WHERE (a.tenant_id,a.project_id)=($1,$2) AND a.record_id=ANY($3::uuid[]) AND tm.disabled_at IS NULL`+scope+`
		GROUP BY `+grouping+` ORDER BY a.record_id`, query.args...)
	if err != nil {
		return nil, err
	}
	defer assignments.Close()
	var recordID string
	membersByRole := make(map[string][]string)
	appendRecord := func() error {
		schedule := schedules[recordID]
		minutes, err := splitPanoramaRecordWorkload(schedule.EstimateMinutes, membersByRole, onlyMember, teamMembers, maxPanoramaMetricObjects-len(result))
		if err != nil {
			return err
		}
		for _, memberID := range slices.Sorted(maps.Keys(minutes)) {
			row := items[recordID]
			row.Name, row.Status, row.MemberID = row.RecordTitle, row.RecordStatus, memberID
			row.workloadTask = len(roleIDs) == 0
			row.workloadUnscheduled = schedule.unscheduled
			row.PlannedStartDate, row.PlannedDueDate = schedule.StartDate, schedule.DueDate
			if schedule.EstimateMinutes != nil {
				share := minutes[memberID]
				row.EstimateMinutes = &share
			}
			result = append(result, row)
		}
		return nil
	}
	for assignments.Next() {
		var id, roleID string
		var raw []byte
		if err := assignments.Scan(&id, &roleID, &raw); err != nil {
			return nil, err
		}
		if recordID != id {
			if err := appendRecord(); err != nil {
				return nil, err
			}
			recordID = id
			clear(membersByRole)
		}
		var members []string
		if err := json.Unmarshal(raw, &members); err != nil {
			return nil, err
		}
		membersByRole[roleID] = members
	}
	if err := assignments.Err(); err != nil {
		return nil, err
	}
	if err := appendRecord(); err != nil {
		return nil, err
	}
	return result, nil
}

// Task assignees form a single group. Status-flow items divide effort across
// populated roles first, then across the members of each role.
func splitPanoramaRecordWorkload(estimate *int, membersByRole map[string][]string, onlyMember string,
	teamMembers panoramaWorkloadMembers, remaining int,
) (map[string]int, error) {
	var roleIDs []string
	for roleID, members := range membersByRole {
		if len(members) != 0 {
			roleIDs = append(roleIDs, roleID)
		}
	}
	slices.Sort(roleIDs)
	minutes := make(map[string]int)
	for roleIndex, roleID := range roleIDs {
		members := sortedRecordNodeTaskAssignees(membersByRole[roleID])
		var roleMinutes int64
		if estimate != nil {
			roleMinutes = recordNodeTaskShare(int64(*estimate), roleIndex, len(roleIDs))
		}
		first, last := 0, len(members)
		if onlyMember != "" {
			index, found := slices.BinarySearch(members, onlyMember)
			if !found {
				continue
			}
			first, last = index, index+1
		}
		for index := first; index < last; index++ {
			memberID := members[index]
			if !teamMembers.includes(memberID) {
				continue
			}
			if _, known := minutes[memberID]; !known && len(minutes) >= remaining {
				return nil, invalid("panorama_metric_object_limit", "全景指标的工作项投入对象超过 5000 条，请缩小查询范围")
			}
			minutes[memberID] += int(recordNodeTaskShare(roleMinutes, index, len(members)))
		}
	}
	return minutes, nil
}
