package schedule

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type flowStatus struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
}

type workflowNode struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	Completion           string   `json:"completion"`
	Restricted           bool     `json:"restricted,omitempty"`
	ScheduleRequired     bool     `json:"scheduleRequired,omitempty"`
	AssigneeMode         string   `json:"assigneeMode,omitempty"`
	RoleIDs              []string `json:"roleIds"`
	BaseDurationWorkdays *int     `json:"baseDurationWorkdays,omitempty"`
	Milestone            bool     `json:"milestone,omitempty"`
}

func effectiveNodeAssigneeMode(node workflowNode) string {
	if node.AssigneeMode == "" {
		return nodeAssigneeModeLinked
	}
	return node.AssigneeMode
}

type workflowNodeEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type nodeFlowDef struct {
	StartNodeID       string             `json:"startNodeId"`
	CompletedStatusID string             `json:"completedStatusId"`
	Nodes             []workflowNode     `json:"nodes"`
	Edges             []workflowNodeEdge `json:"edges"`
}

type flowSnapshot struct {
	Statuses []flowStatus `json:"statuses"`
	NodeFlow *nodeFlowDef `json:"nodeFlow,omitempty"`
}

type planNodeSchedule struct {
	NodeID   string       `json:"nodeId"`
	Schedule itemSchedule `json:"schedule"`
}

type planMilestone struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Date  string `json:"date"`
}

type planSettings struct {
	NodeSchedules []planNodeSchedule
	Milestones    []planMilestone
}

type nodeAttempt struct {
	NodeID               string     `json:"nodeId"`
	Attempt              int        `json:"attempt"`
	State                string     `json:"state"`
	SelectedSuccessorIDs []string   `json:"selectedSuccessorIds"`
	OpenedAt             time.Time  `json:"openedAt"`
	ClosedAt             *time.Time `json:"closedAt,omitempty"`
	InvalidatedAt        *time.Time `json:"invalidatedAt,omitempty"`
}

type nodeState struct {
	Attempts []nodeAttempt
}

func (state nodeState) currentAttempts() map[string]int {
	current := make(map[string]int)
	for i, attempt := range state.Attempts {
		if attempt.InvalidatedAt == nil {
			current[attempt.NodeID] = i
		}
	}
	return current
}

type seedRecord struct {
	ID              string
	Title           string
	Status          string
	Revision        int64
	BusinessLineID  string
	Schedule        *itemSchedule
	AssigneeIDs     []string
	RoleAssignments map[string][]string
}

type fieldDateRange struct {
	StartDate string
	EndDate   string
}

type scheduleSeed struct {
	record               seedRecord
	flow                 flowSnapshot
	settings             planSettings
	state                nodeState
	explicit             map[string][]string
	editors              []string
	date                 fieldDateRange
	dateFieldID          string
	isTask               bool
	hasTaskRow           bool
	baseDurationWorkdays *int
}

const activeNodeEditorSQL = `pm.role IN ('admin','editor') AND m.disabled_at IS NULL`

// A page's already authorized record IDs enter one batched projection. Each
// plan setting and attempt is read on the same pinned flow as the plan page.
func loadScheduleSeeds(ctx context.Context, access readAccess, ids []string) (map[string]scheduleSeed, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	dateFieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("date_field"), authzsql.Param(4), authzsql.Param(5))
	editorVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)

	rows, err := access.tx.QueryContext(ctx, `SELECT r.id,r.title,r.status,r.revision,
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
		=(r.tenant_id,r.project_id,r.type_id,kind.overall_schedule->>'dateRangeFieldId','date_range') AND (`+dateFieldRead+`)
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
			AND `+activeNodeEditorSQL+` AND `+editorVisible+`) editors
	) owners ON flow.snapshot ? 'nodeFlow'
	WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND `+rowVisible,
		access.tenantID(), access.projectID, ids, access.memberID(), access.admin, nodeAttemptPage+1)
	if err != nil {
		return nil, err
	}
	seeds, err := platformdb.ScanRows(rows, scanScheduleSeed)
	if err != nil {
		return nil, err
	}
	return indexBy(seeds, func(seed scheduleSeed) string { return seed.record.ID }), nil
}

func scanScheduleSeed(row platformdb.RowScanner) (scheduleSeed, error) {
	var item scheduleSeed
	var flow, dates, schedules, milestones, roles, attempts, explicit, editors, assignees []byte
	var schedule itemSchedule
	var estimate, baseDuration sql.NullInt32
	if err := row.Scan(&item.record.ID, &item.record.Title, &item.record.Status, &item.record.Revision,
		&item.record.BusinessLineID, &item.isTask, &flow, &item.dateFieldID, &dates, &schedules,
		&milestones, &roles, &attempts, &explicit, &editors, &schedule.StartDate, &schedule.DueDate, &estimate,
		&assignees, &item.hasTaskRow, &baseDuration); err != nil {
		return scheduleSeed{}, err
	}
	for _, part := range []struct {
		raw  []byte
		dest any
	}{
		{flow, &item.flow},
		{schedules, &item.settings.NodeSchedules},
		{milestones, &item.settings.Milestones},
		{roles, &item.record.RoleAssignments},
		{attempts, &item.state.Attempts},
		{explicit, &item.explicit},
		{editors, &item.editors},
		{assignees, &item.record.AssigneeIDs},
	} {
		if err := json.Unmarshal(part.raw, part.dest); err != nil {
			return scheduleSeed{}, err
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

func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, bool) {
	var result fieldDateRange
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return fieldDateRange{}, false
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return fieldDateRange{}, false
		}
		var dest *string
		switch key {
		case "startDate":
			dest = &result.StartDate
		case "endDate":
			dest = &result.EndDate
		default:
			return fieldDateRange{}, false
		}
		if *dest != "" || decoder.Decode(dest) != nil || *dest == "" || !schedulequery.ValidScheduleDate(*dest) {
			return fieldDateRange{}, false
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return fieldDateRange{}, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fieldDateRange{}, false
	}
	if result.StartDate == "" || result.EndDate == "" || result.StartDate > result.EndDate {
		return fieldDateRange{}, false
	}
	return result, true
}

func (seed scheduleSeed) planRootRow() planRow {
	row := planRow{
		ID:                   planRowID(seed.record.ID),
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

type taskOwner struct{ task, root, parent string }

func loadScheduleTaskRoots(ctx context.Context, access readAccess, ids []string) (map[string]taskOwner, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	rows, err := access.tx.QueryContext(ctx, `WITH RECURSIVE owners(endpoint,id,owner_id,path) AS (
		SELECT t.id,t.id,t.owner_id,ARRAY[t.id] FROM tasks t
		WHERE (t.tenant_id,t.project_id)=($1,$2) AND t.id=ANY($3::uuid[])
		UNION ALL
		SELECT o.endpoint,r.id,t.owner_id,o.path||r.id
		FROM owners o JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,o.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE NOT r.id=ANY(o.path) AND cardinality(o.path)<$6 AND `+rowVisible+`
	) SELECT DISTINCT ON (endpoint) endpoint,id,COALESCE(path[2]::text,'') FROM owners
		ORDER BY endpoint,cardinality(path) DESC`,
		access.tenantID(), access.projectID, ids, access.memberID(), access.admin, maxPlanDescendants+1)
	if err != nil {
		return nil, err
	}
	owners, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (taskOwner, error) {
		var result taskOwner
		err := row.Scan(&result.task, &result.root, &result.parent)
		return result, err
	})
	if err != nil {
		return nil, err
	}
	return indexBy(owners, func(row taskOwner) string { return row.task }), nil
}

type schedulePlan struct {
	rows      []planRow
	truncated bool
}

func visibleSchedulePlanParents(ctx context.Context, access readAccess, rootIDs []string) (map[string]struct{}, error) {
	if len(rootIDs) == 0 {
		return nil, nil
	}
	// Check the same active, readable child edge that starts the recursive plan.
	// Roots with only hidden children have the same plan as roots without tasks.
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	rows, err := access.tx.QueryContext(ctx, `SELECT root.id FROM unnest($3::uuid[]) root(id)
		WHERE EXISTS (
			SELECT 1 FROM tasks t
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,root.id)
				AND r.id <> root.id AND `+rowVisible+`
		)`, access.tenantID(), access.projectID, rootIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	parents, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	result := make(map[string]struct{}, len(parents))
	for _, id := range parents {
		result[id] = struct{}{}
	}
	return result, nil
}

func loadSchedulePlans(ctx context.Context, access readAccess, seeds map[string]scheduleSeed,
	rootIDs []string,
) (map[string]schedulePlan, error) {
	parents, err := visibleSchedulePlanParents(ctx, access, rootIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[string]schedulePlan, len(rootIDs))
	var recursive []string
	for _, root := range rootIDs {
		seed, exists := seeds[root]
		if !exists {
			continue
		}
		if _, hasChildren := parents[root]; hasChildren {
			recursive = append(recursive, root)
		} else {
			result[root] = schedulePlan{rows: []planRow{seed.planRootRow()}}
		}
	}
	childVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	for roots := range slices.Chunk(recursive, 32) {
		type scopedRow struct {
			rootID string
			row    planRow
		}
		rows, err := access.tx.QueryContext(ctx, `SELECT root.id,plan.* FROM unnest($3::uuid[]) root(id)
			CROSS JOIN LATERAL (
				WITH RECURSIVE plan_tree(id, parent_id) AS (
					SELECT r.id, NULL::uuid
					FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,root.id)
					UNION ALL
					SELECT child.id, parent.id
					FROM plan_tree parent
					CROSS JOIN LATERAL (
						SELECT r.id
						FROM tasks t JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
						WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,parent.id)
							AND r.id <> root.id AND `+childVisible+`
						ORDER BY t.id
						LIMIT $6
					) child
				), selected AS MATERIALIZED (
					SELECT id, parent_id FROM plan_tree LIMIT $6
				)
				SELECT r.id, r.revision, picked.parent_id, t.id IS NOT NULL, r.title, r.status,
					COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', ''),
					COALESCE(to_char(r.planned_start_date, 'YYYY-MM-DD'), ''),
					COALESCE(to_char(r.planned_due_date, 'YYYY-MM-DD'), ''), r.estimate_minutes, t.base_duration_workdays,
					COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id)
						FROM record_assignees a WHERE (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)), '[]'::jsonb),
					COALESCE((SELECT jsonb_agg(jsonb_build_object('predecessorId',d.predecessor_id,'kind',d.kind,'scheduleLinked',d.schedule_linked) ORDER BY d.predecessor_id)
						FROM task_dependencies d JOIN selected predecessor ON predecessor.id=d.predecessor_id
						WHERE (d.tenant_id,d.project_id,d.task_id)=(r.tenant_id,r.project_id,r.id)), '[]'::jsonb)
				FROM selected picked
				JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,picked.id)
				LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
				JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
					= (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
				LEFT JOIN LATERAL (
					SELECT status_definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
					WHERE status_definition->>'id'=r.status LIMIT 1
				) status ON true
			) plan`,
			access.tenantID(), access.projectID, roots, access.memberID(), access.admin, maxPlanDescendants+2)
		if err != nil {
			return nil, err
		}
		scanned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (scopedRow, error) {
			var result scopedRow
			var err error
			result.row, err = scanPlanRowWithPrefix(row, &result.rootID)
			return result, err
		})
		if err != nil {
			return nil, err
		}
		for _, row := range scanned {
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
		plan.truncated = len(plan.rows) > maxPlanDescendants+1
		activities := assemblePlanActivities(seed.record, seed.settings, &seed.flow, seed.state, seed.explicit, seed.editors)
		if seed.flow.NodeFlow != nil {
			if err := projectNodeDateAccess(ctx, access, seed.record, seed.flow, activities); err != nil {
				return nil, err
			}
		}
		plan.rows = planRowsWithVisibleSchedule(orderPlanRows(root, plan.rows, activities))
		result[root] = plan
	}
	return result, nil
}

func scanPlanRowWithPrefix(row platformdb.RowScanner, prefix ...any) (planRow, error) {
	var result planRow
	var ownerID sql.NullString
	var task bool
	var schedule itemSchedule
	var minutes, baseDuration sql.NullInt32
	var assignees, predecessors []byte
	err := row.Scan(append(prefix, &result.RecordID, &result.RecordRevision, &ownerID, &task, &result.Title, &result.Status, &result.StatusName,
		&result.StatusCategory, &schedule.StartDate, &schedule.DueDate, &minutes, &baseDuration, &assignees, &predecessors)...)
	if err != nil {
		return planRow{}, err
	}
	result.ID, result.Kind = planRowID(result.RecordID), "work_item"
	if task {
		result.Kind = "task"
	}
	if ownerID.Valid {
		result.ParentID = planRowID(ownerID.String)
	}
	if minutes.Valid {
		value := int(minutes.Int32)
		schedule.EstimateMinutes = &value
	}
	if baseDuration.Valid {
		value := int(baseDuration.Int32)
		result.BaseDurationWorkdays = &value
	}
	if schedule.StartDate != "" || schedule.DueDate != "" || schedule.EstimateMinutes != nil {
		result.Schedule = &schedule
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return planRow{}, err
	}
	if err := json.Unmarshal(predecessors, &result.TaskDependencies); err != nil {
		return planRow{}, err
	}
	for _, dependency := range result.TaskDependencies {
		result.PredecessorIDs = append(result.PredecessorIDs, planRowID(dependency.PredecessorID))
	}
	return result, nil
}

func assemblePlanActivities(
	root seedRecord,
	settings planSettings,
	flow *flowSnapshot,
	state nodeState,
	explicitAssignees map[string][]string,
	editors []string,
) []planRow {
	rootKey := planRowID(root.ID)
	var activities []planRow
	for _, milestone := range settings.Milestones {
		activities = append(activities, planRow{
			ID: "milestone:" + root.ID + ":" + milestone.ID, ParentID: rootKey, RecordID: root.ID,
			MilestoneID: milestone.ID, Kind: "milestone", Title: milestone.Title,
			Schedule: &itemSchedule{StartDate: milestone.Date, DueDate: milestone.Date},
		})
	}
	if flow == nil || flow.NodeFlow == nil {
		return activities
	}
	attempts := state.currentAttempts()
	waiting := nodeWaitingForStart(*flow, state, attempts)
	schedules := indexBy(settings.NodeSchedules, func(item planNodeSchedule) string { return item.NodeID })
	predecessors := make(map[string][]string)
	nodePrefix := "node:" + root.ID + ":"
	for _, edge := range flow.NodeFlow.Edges {
		predecessors[edge.To] = append(predecessors[edge.To], nodePrefix+edge.From)
	}
	for _, node := range flow.NodeFlow.Nodes {
		row := planRow{
			ID: nodePrefix + node.ID, ParentID: rootKey, RecordID: root.ID, NodeID: node.ID,
			RecordRevision: root.Revision, Kind: "node", Title: node.Name, Status: nodeInactive,
			BaseDurationWorkdays: node.BaseDurationWorkdays, IsMilestone: node.Milestone,
		}
		if item, ok := schedules[node.ID]; ok {
			sched := item.Schedule
			row.Schedule = &sched
		}
		if index, ok := attempts[node.ID]; ok {
			attempt := state.Attempts[index]
			row.Status = attempt.State
			if attempt.State != nodeSkipped {
				openedAt := attempt.OpenedAt
				row.ActualStartAt, row.ActualEndAt = &openedAt, attempt.ClosedAt
			}
		} else if waiting[node.ID] {
			row.Status = nodeWaiting
		}
		switch node.AssigneeMode {
		case nodeAssigneeModeDirect, nodeAssigneeModeScope:
			if assigned := explicitAssignees[node.ID]; len(assigned) != 0 {
				row.AssigneeIDs = slices.Sorted(maps.Keys(nodeAssigneesFromEditors(root.RoleAssignments, node, assigned, editors)))
			}
		default:
			for _, role := range node.RoleIDs {
				row.AssigneeIDs = append(row.AssigneeIDs, root.RoleAssignments[role]...)
			}
			slices.Sort(row.AssigneeIDs)
			row.AssigneeIDs = slices.Compact(row.AssigneeIDs)
		}
		slices.Sort(predecessors[node.ID])
		row.PredecessorIDs = slices.Compact(predecessors[node.ID])
		activities = append(activities, row)
	}
	return activities
}

type nodeGraph struct {
	incoming map[string][]string
	outgoing map[string][]workflowNodeEdge
	ordered  []string
}

func compileNodeGraph(flow nodeFlowDef) nodeGraph {
	graph := nodeGraph{
		incoming: make(map[string][]string, len(flow.Nodes)),
		outgoing: make(map[string][]workflowNodeEdge, len(flow.Nodes)),
		ordered:  make([]string, 0, len(flow.Nodes)),
	}
	remaining := make(map[string]int, len(flow.Nodes))
	for _, edge := range flow.Edges {
		graph.incoming[edge.To] = append(graph.incoming[edge.To], edge.From)
		graph.outgoing[edge.From] = append(graph.outgoing[edge.From], edge)
		remaining[edge.To]++
	}
	graph.ordered = append(graph.ordered, flow.StartNodeID)
	for i := 0; i < len(graph.ordered); i++ {
		for _, edge := range graph.outgoing[graph.ordered[i]] {
			remaining[edge.To]--
			if remaining[edge.To] == 0 {
				graph.ordered = append(graph.ordered, edge.To)
			}
		}
	}
	return graph
}

func (graph nodeGraph) nextState(state nodeState, current map[string]int, nodeID string) string {
	if _, exists := current[nodeID]; exists {
		return nodeInactive
	}
	parents := graph.incoming[nodeID]
	selected := len(parents) == 0
	for _, parent := range parents {
		index, exists := current[parent]
		if !exists || state.Attempts[index].State == nodeActive {
			return nodeInactive
		}
		selected = selected || slices.Contains(state.Attempts[index].SelectedSuccessorIDs, nodeID)
	}
	if selected {
		return nodeActive
	}
	return nodeSkipped
}

func nodeWaitingForStart(flow flowSnapshot, state nodeState, current map[string]int) map[string]bool {
	graph := compileNodeGraph(*flow.NodeFlow)
	var waiting map[string]bool
	for _, nodeID := range graph.ordered {
		if graph.nextState(state, current, nodeID) == nodeActive {
			if waiting == nil {
				waiting = make(map[string]bool)
			}
			waiting[nodeID] = true
		}
	}
	return waiting
}

func containsNodeRole(roles []string, assignments map[string][]string, memberID string) bool {
	return slices.ContainsFunc(roles, func(role string) bool { return slices.Contains(assignments[role], memberID) })
}

func nodeAssigneesFromEditors(roles map[string][]string, node workflowNode, explicit, editors []string) map[string]bool {
	eligible := make(map[string]bool)
	mode := effectiveNodeAssigneeMode(node)
	for _, memberID := range editors {
		assigned := slices.Contains(explicit, memberID)
		if mode == nodeAssigneeModeLinked {
			assigned = containsNodeRole(node.RoleIDs, roles, memberID)
		} else if mode == nodeAssigneeModeScope {
			assigned = assigned && containsNodeRole(node.RoleIDs, roles, memberID)
		}
		if assigned {
			eligible[memberID] = true
		}
	}
	return eligible
}

func projectNodeDateAccess(ctx context.Context, access readAccess, root seedRecord, flow flowSnapshot, rows []planRow) error {
	definitions := indexBy(flow.NodeFlow.Nodes, func(node workflowNode) string { return node.ID })
	var delegated, checkedDelegation bool
	for i := range rows {
		row := &rows[i]
		node, exists := definitions[row.NodeID]
		if !exists {
			continue
		}
		if node.Completion == automaticNodeCompletion {
			row.nodeScheduleVisible = true
			continue
		}
		allowed := !node.Restricted || access.admin || slices.Contains(row.AssigneeIDs, access.memberID())
		if node.Restricted && !access.admin && !access.isApplication() && !allowed {
			if !checkedDelegation {
				canManage, err := canManageRestrictedNode(ctx, access, root.ID, root.BusinessLineID)
				if err != nil {
					return err
				}
				delegated, checkedDelegation = canManage, true
			}
			allowed = allowed || delegated
		}
		row.nodeScheduleVisible = allowed
	}
	return nil
}

func canManageRestrictedNode(ctx context.Context, access readAccess, recordID, businessLineID string) (bool, error) {
	if access.admin {
		return true, nil
	}
	role, err := resolveBusinessLineNodeGrant(ctx, access, recordID, businessLineID)
	return role == businessLineSuperAdmin, err
}

func resolveBusinessLineNodeGrant(ctx context.Context, access readAccess, recordID, businessLineID string) (string, error) {
	if businessLineID == "" || (!access.admin && !access.projectEditor) || access.isApplication() {
		return "", nil
	}
	var role string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(space_id, id, parent_id, active, depth) AS (
		SELECT line.space_id, line.id, line.parent_id, line.active, 1
		FROM records record
		JOIN projects project ON (project.tenant_id, project.id, project.space_id)
			= (record.tenant_id, record.project_id, record.business_line_space_id)
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id)
			= (record.tenant_id, project.space_id, record.business_line_id)
		WHERE (record.tenant_id, record.project_id, record.id, record.business_line_id) = ($1, $2, $3, $4)
			AND record.archived_at IS NULL
		UNION ALL
		SELECT parent.space_id, parent.id, parent.parent_id, parent.active, child.depth + 1
		FROM ancestors child
		JOIN space_business_lines parent ON (parent.tenant_id, parent.space_id, parent.id) = ($1, child.space_id, child.parent_id)
		WHERE child.depth < $6
	)
	SELECT COALESCE((
		SELECT grant_entry.role FROM ancestors line
		JOIN space_business_line_node_grants grant_entry ON (grant_entry.tenant_id, grant_entry.space_id, grant_entry.business_line_id, grant_entry.member_id)
			= ($1, line.space_id, line.id, $5)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (grant_entry.tenant_id, grant_entry.member_id)
		WHERE (line.depth = 1 OR grant_entry.include_descendants) AND member.disabled_at IS NULL
			AND (SELECT bool_and(active) AND bool_or(parent_id IS NULL) FROM ancestors)
		ORDER BY (grant_entry.role = 'super_admin') DESC LIMIT 1
	), '')`, access.tenantID(), access.projectID, recordID, businessLineID, access.memberID(), maxBusinessLineDepth).Scan(&role)
	return role, err
}

func planRowsWithVisibleSchedule(rows []planRow) []planRow {
	visible := make([]planRow, 0, len(rows))
	for _, row := range rows {
		if row.Kind != "node" || row.nodeScheduleVisible {
			visible = append(visible, row)
		}
	}
	return visible
}

func orderPlanRows(rootID string, records, extras []planRow) []planRow {
	rootKey := planRowID(rootID)
	children := make(map[string][]planRow)
	var root planRow
	for _, record := range records {
		if record.ID == rootKey {
			root = record
		} else {
			children[record.ParentID] = append(children[record.ParentID], record)
		}
	}
	rows := make([]planRow, 0, min(len(records), maxPlanDescendants+1)+len(extras))
	rows = append(rows, root)
	rows = append(rows, extras...)
	remaining := maxPlanDescendants
	var appendChildren func(string)
	appendChildren = func(parent string) {
		siblings := children[parent]
		slices.SortFunc(siblings, func(a, b planRow) int {
			if title := strings.Compare(a.Title, b.Title); title != 0 {
				return title
			}
			return strings.Compare(a.ID, b.ID)
		})
		for _, row := range siblings {
			if remaining == 0 {
				return
			}
			remaining--
			rows = append(rows, row)
			appendChildren(row.ID)
		}
	}
	appendChildren(rootKey)
	visible := indexBy(rows, func(row planRow) string { return row.ID })
	for i := range rows {
		rows[i].PredecessorIDs = slices.DeleteFunc(rows[i].PredecessorIDs, func(id string) bool {
			_, exists := visible[id]
			return !exists
		})
		rows[i].TaskDependencies = slices.DeleteFunc(rows[i].TaskDependencies, func(edge taskDependency) bool {
			_, exists := visible[planRowID(edge.PredecessorID)]
			return !exists
		})
	}
	return rows
}
