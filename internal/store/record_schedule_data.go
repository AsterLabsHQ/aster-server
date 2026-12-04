package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authzsql"
)

type recordScheduleSeed struct {
	record               Record
	flow                 recordFlowSnapshot
	settings             RecordPlanSettings
	state                recordNodeState
	explicit             map[string][]string
	editors              []string
	date                 fieldDateRange
	dateFieldID          string
	isTask               bool
	hasTaskRow           bool
	baseDurationWorkdays *int
}

// A page's already authorized record IDs enter one batched projection. Each
// plan setting and attempt is read on the same pinned flow as the plan page.
func loadRecordScheduleSeeds(ctx context.Context, access recordAccess, ids []string) (map[string]recordScheduleSeed, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	seeds, err := queryRows(ctx, access.tx, scanRecordScheduleSeed, `SELECT r.id,r.title,r.status,r.revision,
		COALESCE(r.business_line_id,''),kind.is_task,flow.snapshot,COALESCE(date_field.id,''),r.attributes->date_field.id,
		CASE WHEN plan.flow_config_revision=r.flow_config_revision AND plan.flow_key=r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END,
		COALESCE(plan.milestones,'[]'::jsonb),
		COALESCE((SELECT jsonb_object_agg(roles.role_id,roles.members) FROM (
			SELECT a.role_id,jsonb_agg(a.member_id ORDER BY a.member_id) members
			FROM record_role_assignments a WHERE (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)
			GROUP BY a.role_id) roles),'{}'::jsonb),
		COALESCE(attempts.items,'[]'::jsonb),COALESCE(owners.sets,'{}'::jsonb),COALESCE(owners.editors,'[]'::jsonb),
		COALESCE(to_char(r.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(r.planned_due_date,'YYYY-MM-DD'),''),r.estimate_minutes,
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id) FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)),'[]'::jsonb),
		own_task.id IS NOT NULL,own_task.base_duration_workdays
	FROM records r
	JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	LEFT JOIN tasks own_task ON (own_task.tenant_id,own_task.project_id,own_task.id)=(r.tenant_id,r.project_id,r.id)
	LEFT JOIN field_defs date_field ON (date_field.tenant_id,date_field.project_id,date_field.type_id,date_field.id,date_field.kind)
		=(r.tenant_id,r.project_id,r.type_id,kind.overall_schedule->>'dateRangeFieldId','date_range') AND `+
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("date_field"), authzsql.Param(4), authzsql.Param(5))+`
	LEFT JOIN LATERAL (
		SELECT p.flow_config_revision,p.flow_key,p.node_schedules,p.milestones FROM record_plan_revisions p
		WHERE (p.tenant_id,p.project_id,p.record_id)=(r.tenant_id,r.project_id,r.id) ORDER BY p.revision DESC LIMIT 1
	) plan ON true
	LEFT JOIN LATERAL (
		SELECT jsonb_agg(stored.snapshot ORDER BY stored.position) items FROM (
			SELECT DISTINCT ON (position) position,snapshot FROM (
				SELECT latest.position,latest.snapshot
				FROM jsonb_array_elements(COALESCE(flow.snapshot#>'{nodeFlow,nodes}','[]'::jsonb)) node
				CROSS JOIN LATERAL (
					SELECT a.position,a.snapshot FROM record_node_attempts a
					WHERE (a.tenant_id,a.project_id,a.record_id,a.node_id)=(r.tenant_id,r.project_id,r.id,node->>'id')
					ORDER BY a.attempt DESC LIMIT 1
				) latest
				UNION ALL
				(SELECT a.position,a.snapshot FROM record_node_attempts a
					WHERE (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)
					ORDER BY a.position DESC LIMIT $6)
			) histories ORDER BY position
		) stored
	) attempts ON flow.snapshot ? 'nodeFlow'
	LEFT JOIN LATERAL (
		WITH explicit AS MATERIALIZED (
			SELECT a.node_id,a.member_id FROM record_node_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.type_id,a.flow_config_revision,a.flow_key)
				=(r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
		)
		SELECT (SELECT jsonb_object_agg(node_id,members) FROM (
			SELECT node_id,jsonb_agg(member_id ORDER BY member_id) members FROM explicit GROUP BY node_id
		) by_node) sets,
		(SELECT jsonb_agg(pm.member_id) FROM project_members pm
			JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
			WHERE (pm.tenant_id,pm.project_id)=(r.tenant_id,r.project_id)
			AND pm.member_id IN (SELECT member_id FROM explicit)
			AND `+eligibleRecordNodeEditorSQL()+`) editors
	) owners ON flow.snapshot ? 'nodeFlow'
	WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active),
		access.actor.TenantID, access.projectID, ids, access.memberID(), access.admin, recordNodeAttemptPage+1)
	if err != nil {
		return nil, err
	}
	return indexBy(seeds, func(seed recordScheduleSeed) string { return seed.record.ID }), nil
}

func scanRecordScheduleSeed(row scanner) (recordScheduleSeed, error) {
	var item recordScheduleSeed
	var flow, dates, schedules, milestones, roles, attempts, explicit, editors, assignees []byte
	var schedule Schedule
	var estimate, baseDuration sql.NullInt32
	if err := row.Scan(&item.record.ID, &item.record.Title, &item.record.Status, &item.record.Revision,
		&item.record.BusinessLineID, &item.isTask, &flow, &item.dateFieldID, &dates, &schedules,
		&milestones, &roles, &attempts, &explicit, &editors, &schedule.StartDate, &schedule.DueDate, &estimate,
		&assignees, &item.hasTaskRow, &baseDuration); err != nil {
		return recordScheduleSeed{}, err
	}
	for _, part := range []struct {
		raw  []byte
		dest any
	}{{flow, &item.flow}, {schedules, &item.settings.NodeSchedules}, {milestones, &item.settings.Milestones},
		{roles, &item.record.RoleAssignments}, {attempts, &item.state.Attempts}, {explicit, &item.explicit},
		{editors, &item.editors}, {assignees, &item.record.AssigneeIDs}} {
		if err := json.Unmarshal(part.raw, part.dest); err != nil {
			return recordScheduleSeed{}, err
		}
	}
	if len(dates) != 0 {
		item.date, _ = parseFieldDateRange(dates)
	}
	if estimate.Valid {
		minutes := int(estimate.Int32)
		schedule.EstimateMinutes = &minutes
	}
	if schedule.StartDate != "" || schedule.DueDate != "" || schedule.EstimateMinutes != nil {
		item.record.Schedule = &schedule
	}
	if baseDuration.Valid {
		days := int(baseDuration.Int32)
		item.baseDurationWorkdays = &days
	}
	return item, nil
}

func (seed recordScheduleSeed) planRootRow() RecordPlanRow {
	row := RecordPlanRow{
		ID:                   recordPlanRowID(seed.record.ID),
		RecordID:             seed.record.ID,
		RecordRevision:       seed.record.Revision,
		Kind:                 "work_item",
		Title:                seed.record.Title,
		Status:               seed.record.Status,
		Schedule:             seed.record.Schedule,
		BaseDurationWorkdays: seed.baseDurationWorkdays,
		AssigneeIDs:          seed.record.AssigneeIDs,
	}
	if seed.hasTaskRow {
		row.Kind = "task"
	}
	for _, status := range seed.flow.Statuses {
		if status.ID == row.Status {
			row.StatusName, row.StatusCategory = status.Name, status.Category
			break
		}
	}
	return row
}

type recordScheduleTaskOwner struct{ task, root, parent string }

func loadRecordScheduleTaskRoots(ctx context.Context, access recordAccess, ids []string) (map[string]recordScheduleTaskOwner, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := queryRows(ctx, access.tx, func(row scanner) (recordScheduleTaskOwner, error) {
		var result recordScheduleTaskOwner
		err := row.Scan(&result.task, &result.root, &result.parent)
		return result, err
	}, `WITH RECURSIVE owners(endpoint,id,owner_id,path) AS (
		SELECT t.id,t.id,t.owner_id,ARRAY[t.id] FROM tasks t
		WHERE (t.tenant_id,t.project_id)=($1,$2) AND t.id=ANY($3::uuid[])
		UNION ALL
		SELECT o.endpoint,r.id,t.owner_id,o.path||r.id
		FROM owners o JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,o.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE NOT r.id=ANY(o.path) AND cardinality(o.path)<$6 AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
	) SELECT DISTINCT ON (endpoint) endpoint,id,COALESCE(path[2]::text,'') FROM owners
		ORDER BY endpoint,cardinality(path) DESC`,
		access.actor.TenantID, access.projectID, ids, access.memberID(), access.admin, maxRecordPlanDescendants+1)
	if err != nil {
		return nil, err
	}
	return indexBy(rows, func(row recordScheduleTaskOwner) string { return row.task }), nil
}

type recordSchedulePlan struct {
	rows      []RecordPlanRow
	truncated bool
}

func visibleSchedulePlanParents(ctx context.Context, access recordAccess, rootIDs []string) (map[string]struct{}, error) {
	if len(rootIDs) == 0 {
		return nil, nil
	}
	// Check the same active, readable child edge that starts the recursive plan.
	// Roots with only hidden children have the same plan as roots without tasks.
	parents, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT root.id FROM unnest($3::uuid[]) root(id)
		WHERE EXISTS (
			SELECT 1 FROM tasks t
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,root.id)
				AND r.id <> root.id AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
		)`, access.actor.TenantID, access.projectID, rootIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	result := make(map[string]struct{}, len(parents))
	for _, id := range parents {
		result[id] = struct{}{}
	}
	return result, nil
}

func loadRecordSchedulePlans(ctx context.Context, access recordAccess, seeds map[string]recordScheduleSeed,
	rootIDs []string,
) (map[string]recordSchedulePlan, error) {
	parents, err := visibleSchedulePlanParents(ctx, access, rootIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[string]recordSchedulePlan, len(rootIDs))
	var recursive []string
	for _, root := range rootIDs {
		seed, exists := seeds[root]
		if !exists {
			continue
		}
		if _, hasChildren := parents[root]; hasChildren {
			recursive = append(recursive, root)
		} else {
			result[root] = recordSchedulePlan{rows: []RecordPlanRow{seed.planRootRow()}}
		}
	}
	for roots := range slices.Chunk(recursive, 32) {
		type scopedRow struct {
			rootID string
			row    RecordPlanRow
		}
		rows, err := queryRows(ctx, access.tx, func(row scanner) (scopedRow, error) {
			var result scopedRow
			var err error
			result.row, err = scanRecordPlanRowWithPrefix(row, &result.rootID)
			return result, err
		}, `SELECT root.id,plan.* FROM unnest($3::uuid[]) root(id)
			CROSS JOIN LATERAL (`+recordPlanRowsSQL("root.id")+`) plan`,
			access.actor.TenantID, access.projectID, roots, access.memberID(), access.admin, maxRecordPlanDescendants+2)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			plan := result[row.rootID]
			plan.rows = append(plan.rows, row.row)
			result[row.rootID] = plan
		}
	}
	for _, root := range rootIDs {
		seed, exists := seeds[root]
		if !exists {
			continue
		}
		plan := result[root]
		plan.truncated = len(plan.rows) > maxRecordPlanDescendants+1
		activities := assembleRecordPlanActivities(seed.record, seed.settings, &seed.flow, seed.state, seed.explicit, seed.editors)
		if seed.flow.NodeFlow != nil {
			if err := projectRecordPlanNodeDateAccess(ctx, access, seed.record, seed.flow, activities); err != nil {
				return nil, err
			}
		}
		plan.rows = planRowsWithVisibleSchedule(orderRecordPlanRows(root, plan.rows, activities))
		result[root] = plan
	}
	return result, nil
}
