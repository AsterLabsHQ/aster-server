package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

type RecordPlan struct {
	RecordID                    string                              `json:"recordId"`
	RecordRevision              int64                               `json:"recordRevision"`
	CanEdit                     bool                                `json:"canEdit"`
	CanPublishDirect            *bool                               `json:"canPublishDirect,omitempty"`
	Settings                    RecordPlanSettings                  `json:"settings"`
	Rows                        []RecordPlanRow                     `json:"rows"`
	Truncated                   bool                                `json:"truncated,omitempty"`
	DateRules                   []RecordPlanDateRule                `json:"dateRules,omitempty"`
	DateRulesOverridden         bool                                `json:"dateRulesOverridden,omitempty"`
	CrossProjectDateRulePresets []ProjectCrossProjectDateRulePreset `json:"crossProjectDateRulePresets,omitempty"`
	CriticalPath                *RecordPlanCriticalPath             `json:"criticalPath,omitempty"`
	Baseline                    *RecordPlanBaselineSummary          `json:"baseline,omitempty"`
	BaselinePartial             bool                                `json:"baselinePartial,omitempty"`
}

type RecordPlanRow struct {
	ID                          string                           `json:"id"`
	ParentID                    string                           `json:"parentId,omitempty"`
	RecordID                    string                           `json:"recordId"`
	RecordRevision              int64                            `json:"recordRevision,omitempty"`
	NodeID                      string                           `json:"nodeId,omitempty"`
	MilestoneID                 string                           `json:"milestoneId,omitempty"`
	IsMilestone                 bool                             `json:"isMilestone,omitempty"`
	Kind                        string                           `json:"kind"`
	Title                       string                           `json:"title"`
	Status                      string                           `json:"status,omitempty"`
	StatusName                  string                           `json:"statusName,omitempty"`
	StatusCategory              string                           `json:"statusCategory,omitempty"`
	Schedule                    *Schedule                        `json:"schedule,omitempty"`
	BaseDurationWorkdays        *int                             `json:"baseDurationWorkdays,omitempty"`
	PlannedDurationWorkdays     *int                             `json:"plannedDurationWorkdays,omitempty"`
	PredecessorIDs              []string                         `json:"predecessorIds,omitempty"`
	TaskDependencies            []TaskDependency                 `json:"taskDependencies,omitempty"`
	CanEditTaskDependencies     bool                             `json:"canEditTaskDependencies,omitempty"`
	ActivityDependencies        []PlanActivityDependency         `json:"activityDependencies,omitempty"`
	CanEditActivityDependencies bool                             `json:"canEditActivityDependencies,omitempty"`
	CanEditDraftAssignees       bool                             `json:"canEditDraftAssignees,omitempty"`
	CanCoverTaskDates           bool                             `json:"canCoverTaskDates,omitempty"`
	CanEditMilestoneDue         bool                             `json:"canEditMilestoneDue,omitempty"`
	AssigneeIDs                 []string                         `json:"assigneeIds,omitempty"`
	PlanDeliverables            *RecordPlanDeliverableOptions    `json:"planDeliverables,omitempty"`
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable `json:"generatedDeliverables,omitempty"`
	ActualStartAt               *time.Time                       `json:"actualStartAt,omitempty"`
	ActualEndAt                 *time.Time                       `json:"actualEndAt,omitempty"`
	CriticalPath                *RecordPlanRowCriticalPath       `json:"criticalPath,omitempty"`
	BaselineSchedule            *Schedule                        `json:"baselineSchedule,omitempty"`
	ElementsTotal               *int                             `json:"elementsTotal,omitempty"`
	ElementsSatisfied           *int                             `json:"elementsSatisfied,omitempty"`
	ElementsBlocking            *int                             `json:"elementsBlocking,omitempty"`
	ElementsHidden              bool                             `json:"elementsHidden,omitempty"`
}

const maxRecordPlanDescendants = 500

func (s *Store) RecordPlan(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlan, error) {
	return s.RecordPlanWithOptions(ctx, actor, projectID, recordID, RecordPlanOptions{})
}

func (s *Store) RecordPlanWithOptions(ctx context.Context, actor Principal, projectID, recordID string, options RecordPlanOptions) (RecordPlan, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlan{}, err
	}
	defer tx.Rollback()
	configRevision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordPlan{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlan{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordPlan{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlan{}, err
	}
	if canEdit {
		action, err := access.loadRecordActionAccess(ctx, root.ID)
		if err != nil {
			return RecordPlan{}, err
		}
		canEdit, err = action.allows(ctx, access, root, action.policy.Update, false)
		if err != nil {
			return RecordPlan{}, err
		}
	}
	settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlan{}, err
	}
	records, truncated, err := selectRecordPlanRows(ctx, access, recordID)
	if err != nil {
		return RecordPlan{}, err
	}
	extras, flow, err := projectRecordPlanActivities(ctx, access, root, settings)
	if err != nil {
		return RecordPlan{}, err
	}
	var canPublishDirect *bool
	canEditDeliverables := canEdit
	if configuredRecordPlanDraftPermissions(flow) != nil {
		editDraft, allowed, err := recordPlanDraftPermissions(ctx, access, root, flow)
		if err != nil {
			return RecordPlan{}, err
		}
		allowed = allowed && canEdit
		canPublishDirect = &allowed
		canEditDeliverables = canEdit && editDraft
	}
	if canEdit && flow != nil && flow.NodeFlow != nil {
		if err := projectRecordPlanNodeDateAccess(ctx, access, root, *flow, extras); err != nil {
			return RecordPlan{}, err
		}
	}
	rows := orderRecordPlanRows(recordID, records, extras)
	if err := projectRecordPlanPlannedDurations(ctx, access, rows); err != nil {
		return RecordPlan{}, err
	}
	if canEdit {
		if err := projectRecordPlanTaskEditAccess(ctx, access, rows, false); err != nil {
			return RecordPlan{}, err
		}
		if !actor.IsApplication() {
			for i := range rows {
				if rows[i].Kind == "task" {
					rows[i].CanEditDraftAssignees = rows[i].CanEditTaskDependencies
				}
			}
		}
	}
	if err := projectPlanActivityDependencies(ctx, access, recordID, rows); err != nil {
		return RecordPlan{}, err
	}
	if err := projectRecordPlanDeliverableOptions(ctx, access, configRevision, canEditDeliverables, root, flow, rows); err != nil {
		return RecordPlan{}, err
	}
	if err := projectGeneratedPlanDeliverables(ctx, access, root, flow, rows); err != nil {
		return RecordPlan{}, err
	}
	var crossProjectPresets []ProjectCrossProjectDateRulePreset
	if flow != nil && flow.NodeFlow != nil {
		crossProjectPresets = slices.Clone(flow.NodeFlow.CrossProjectDateRulePresets)
	}
	dateRules, err := loadEffectiveRecordPlanDateRules(ctx, access, root.ID, flow, settings.dateRules)
	if err != nil {
		return RecordPlan{}, err
	}
	var criticalPath *RecordPlanCriticalPath
	if options.CriticalPath {
		criticalPath, err = attachRecordPlanCriticalPath(ctx, access, root, truncated, rows)
		if err != nil {
			return RecordPlan{}, err
		}
	}
	var baselineSummary *RecordPlanBaselineSummary
	var baselinePartial bool
	if options.BaselineID != "" {
		baseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, options.BaselineID)
		if err != nil {
			return RecordPlan{}, err
		}
		copySummary := baseline.RecordPlanBaselineSummary
		baselineSummary = &copySummary
		baselinePartial = baseline.Partial
		byID := make(map[string]*Schedule, len(baseline.Rows))
		for _, baseRow := range baseline.Rows {
			if baseRow.Schedule != nil {
				byID[baseRow.ID] = cloneSchedule(baseRow.Schedule)
			}
		}
		for i := range rows {
			if sched, ok := byID[rows[i].ID]; ok {
				rows[i].BaselineSchedule = sched
			}
		}
	}
	return RecordPlan{
		RecordID: recordID, RecordRevision: root.Revision, CanEdit: canEdit,
		CanPublishDirect: canPublishDirect,
		Settings:         settings, Rows: rows, Truncated: truncated,
		DateRules:                   projectRecordPlanDateRules(rows, dateRules),
		DateRulesOverridden:         settings.dateRules != nil,
		CrossProjectDateRulePresets: crossProjectPresets,
		CriticalPath:                criticalPath,
		Baseline:                    baselineSummary,
		BaselinePartial:             baselinePartial,
	}, tx.Commit()
}

func recordPlanRowID(recordID string) string { return "record:" + recordID }

func projectRecordPlanNodeDateAccess(ctx context.Context, access recordAccess, root Record, flow recordFlowSnapshot, rows []RecordPlanRow) error {
	definitions := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	var delegated, checkedDelegation bool
	for i := range rows {
		row := &rows[i]
		node, exists := definitions[row.NodeID]
		if !exists {
			continue
		}
		if node.Completion == automaticNodeCompletion {
			row.CanEditActivityDependencies = true
			continue
		}
		allowed := !node.Restricted || access.admin || slices.Contains(row.AssigneeIDs, access.memberID())
		manualAssignment := !node.Milestone && effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked
		if node.Restricted && !access.admin && !access.actor.IsApplication() && (!allowed || manualAssignment) {
			if !checkedDelegation {
				canManage, err := canManageRestrictedRecordNode(ctx, access, root)
				if err != nil {
					return err
				}
				delegated, checkedDelegation = canManage, true
			}
			allowed = allowed || delegated
		}
		row.CanEditActivityDependencies = allowed
		row.CanCoverTaskDates = allowed && !node.Milestone
		row.CanEditMilestoneDue = allowed && node.Milestone
		row.CanEditDraftAssignees = manualAssignment && !access.actor.IsApplication() &&
			editableRecordNodeAssignees(node, root, flow, row.Status, access.admin || delegated)
	}
	return nil
}

func projectRecordPlanTaskEditAccess(ctx context.Context, access recordAccess, rows []RecordPlanRow, lockGroups bool) error {
	indexes := make(map[string]int)
	var ids []string
	for index, row := range rows {
		if row.Kind != "task" {
			continue
		}
		if access.admin {
			rows[index].CanEditTaskDependencies = true
			continue
		}
		indexes[row.RecordID] = index
		ids = append(ids, row.RecordID)
	}
	if len(ids) == 0 {
		return nil
	}
	type taskUpdateAccess struct {
		id     string
		action recordActionAccess
		roles  []string
	}
	metadata, err := queryRows(ctx, access.tx, func(row scanner) (taskUpdateAccess, error) {
		var item taskUpdateAccess
		var rule, roles []byte
		if err := row.Scan(&item.id, &item.action.creatorMemberID, &rule, &roles); err != nil {
			return item, err
		}
		if len(rule) != 0 {
			if err := json.Unmarshal(rule, &item.action.policy.Update); err != nil {
				return item, err
			}
		}
		return item, json.Unmarshal(roles, &item.roles)
	}, `SELECT r.id, COALESCE(r.created_by_member_id, ''), kind.action_policy->'update', `+actorRecordActionRolesSQL+`
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`,
		access.actor.TenantID, access.projectID, ids, access.memberID())
	if err != nil {
		return err
	}
	matchGroups := func(groups []string) (bool, error) { return access.matchesGroups(ctx, groups, lockGroups) }
	for _, item := range metadata {
		row := &rows[indexes[item.id]]
		record := Record{AssigneeIDs: row.AssigneeIDs, RoleAssignments: make(map[string][]string, len(item.roles))}
		for _, role := range item.roles {
			record.RoleAssignments[role] = []string{access.memberID()}
		}
		allowed, err := item.action.allowsActionWithGroups(access, record, item.action.policy.Update, false, matchGroups)
		if err != nil {
			return err
		}
		row.CanEditTaskDependencies = allowed
	}
	return nil
}

func selectRecordPlanRows(ctx context.Context, access recordAccess, rootID string) ([]RecordPlanRow, bool, error) {
	// Limit the recursive walk itself. Only matched active children enter the
	// next frontier, so a hidden owner also keeps its subtree out of the plan.
	rows, err := queryRows(ctx, access.tx, scanRecordPlanRow, `WITH RECURSIVE plan_tree(id, parent_id) AS (
		SELECT r.id, NULL::uuid
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		UNION ALL
		SELECT child.id, parent.id
		FROM plan_tree parent
		CROSS JOIN LATERAL (
			SELECT r.id
			FROM tasks t JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,parent.id)
				AND r.archived_at IS NULL AND r.id <> $3 AND `+recordVisibilitySQL("r", "$4", "$5")+`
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
	) status ON true`, access.actor.TenantID, access.projectID, rootID, access.memberID(), access.admin,
		maxRecordPlanDescendants+2)
	if err != nil {
		return nil, false, err
	}
	return rows, len(rows) > maxRecordPlanDescendants+1, nil
}

func scanRecordPlanRow(row scanner) (RecordPlanRow, error) {
	var result RecordPlanRow
	var ownerID sql.NullString
	var task bool
	var schedule Schedule
	var minutes, baseDuration sql.NullInt32
	var assignees, predecessors []byte
	err := row.Scan(&result.RecordID, &result.RecordRevision, &ownerID, &task, &result.Title, &result.Status, &result.StatusName, &result.StatusCategory,
		&schedule.StartDate, &schedule.DueDate, &minutes, &baseDuration, &assignees, &predecessors)
	if err != nil {
		return RecordPlanRow{}, err
	}
	result.ID, result.Kind = recordPlanRowID(result.RecordID), "work_item"
	if task {
		result.Kind = "task"
	}
	if ownerID.Valid {
		result.ParentID = recordPlanRowID(ownerID.String)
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
		return RecordPlanRow{}, err
	}
	if err := json.Unmarshal(predecessors, &result.TaskDependencies); err != nil {
		return RecordPlanRow{}, err
	}
	for _, dependency := range result.TaskDependencies {
		result.PredecessorIDs = append(result.PredecessorIDs, recordPlanRowID(dependency.PredecessorID))
	}
	return result, nil
}

func projectRecordPlanActivities(ctx context.Context, access recordAccess, root Record, settings RecordPlanSettings) ([]RecordPlanRow, *recordFlowSnapshot, error) {
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID)
	if err != nil {
		return nil, nil, err
	}
	rootKey := recordPlanRowID(root.ID)
	var activities []RecordPlanRow
	for _, milestone := range settings.Milestones {
		activities = append(activities, RecordPlanRow{
			ID: "milestone:" + root.ID + ":" + milestone.ID, ParentID: rootKey, RecordID: root.ID,
			MilestoneID: milestone.ID, Kind: "milestone", Title: milestone.Title,
			Schedule: &Schedule{StartDate: milestone.Date, DueDate: milestone.Date},
		})
	}
	if flow == nil || flow.NodeFlow == nil {
		return activities, flow, nil
	}
	state, err := loadRecordNodeState(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID, flow.NodeFlow.Nodes)
	if err != nil {
		return nil, nil, err
	}
	var explicitAssignees map[string][]string
	var editors []string
	if slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
		return node.AssigneeMode == NodeAssigneeModeDirect || node.AssigneeMode == NodeAssigneeModeRoleScope
	}) {
		explicitAssignees, err = loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID)
		if err != nil {
			return nil, nil, err
		}
		if len(explicitAssignees) > 0 {
			var selected []string
			for _, members := range explicitAssignees {
				selected = append(selected, members...)
			}
			editors, err = recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID, selected)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	attempts := state.currentAttempts()
	waiting := recordNodeWaitingForStart(*flow, state, attempts)
	schedules := indexBy(settings.NodeSchedules, func(item RecordPlanNodeSchedule) string { return item.NodeID })
	predecessors := make(map[string][]string)
	nodePrefix := "node:" + root.ID + ":"
	for _, edge := range flow.NodeFlow.Edges {
		predecessors[edge.To] = append(predecessors[edge.To], nodePrefix+edge.From)
	}
	for _, node := range flow.NodeFlow.Nodes {
		row := RecordPlanRow{
			ID: nodePrefix + node.ID, ParentID: rootKey, RecordID: root.ID, NodeID: node.ID,
			RecordRevision: root.Revision, Kind: "node", Title: node.Name, Status: nodeInactive,
			BaseDurationWorkdays: node.BaseDurationWorkdays, IsMilestone: node.Milestone,
		}
		if item, ok := schedules[node.ID]; ok {
			row.Schedule = &item.Schedule
		}
		if index, ok := attempts[node.ID]; ok {
			attempt := state.Attempts[index]
			row.Status = attempt.State
			if attempt.State != nodeSkipped {
				row.ActualStartAt, row.ActualEndAt = &attempt.OpenedAt, attempt.ClosedAt
			}
		} else if waiting[node.ID] {
			row.Status = nodeWaiting
		}
		switch node.AssigneeMode {
		case NodeAssigneeModeDirect, NodeAssigneeModeRoleScope:
			if assigned := explicitAssignees[node.ID]; len(assigned) != 0 {
				row.AssigneeIDs = slices.Sorted(maps.Keys(recordNodeAssigneesFromEditors(root.RoleAssignments, node, assigned, editors)))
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
	return activities, flow, nil
}

func orderRecordPlanRows(rootID string, records, extras []RecordPlanRow) []RecordPlanRow {
	rootKey := recordPlanRowID(rootID)
	children := make(map[string][]RecordPlanRow)
	var root RecordPlanRow
	for _, record := range records {
		if record.ID == rootKey {
			root = record
		} else {
			children[record.ParentID] = append(children[record.ParentID], record)
		}
	}
	rows := make([]RecordPlanRow, 0, min(len(records), maxRecordPlanDescendants+1)+len(extras))
	rows = append(rows, root)
	rows = append(rows, extras...)
	remaining := maxRecordPlanDescendants
	var appendChildren func(string)
	appendChildren = func(parent string) {
		siblings := children[parent]
		slices.SortFunc(siblings, func(a, b RecordPlanRow) int {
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
	visible := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	for i := range rows {
		rows[i].PredecessorIDs = slices.DeleteFunc(rows[i].PredecessorIDs, func(id string) bool {
			_, exists := visible[id]
			return !exists
		})
		rows[i].TaskDependencies = slices.DeleteFunc(rows[i].TaskDependencies, func(edge TaskDependency) bool {
			_, exists := visible[recordPlanRowID(edge.PredecessorID)]
			return !exists
		})
	}
	return rows
}
