package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const (
	maxPlanDeliverableTargets = 100
	formulaFieldKind          = "formula"

	currentPlanDeliverableConclusionPinSQL = `g.conclusion_node_id <> ''
	AND (r.flow_key,r.flow_config_revision,` + planningtx.RecordWorkflowEpochForRecordSQL + `)
		= (g.conclusion_workflow_id,g.conclusion_flow_config_revision,g.conclusion_workflow_epoch)`
)

// RecordPlan returns the projected plan tree for one work item with default options.
func (s *Service) RecordPlan(ctx context.Context, actor planningbiz.Actor, projectID, recordID string) (planningbiz.RecordPlan, error) {
	return s.RecordPlanWithOptions(ctx, actor, projectID, recordID, planningbiz.RecordPlanOptions{})
}

// RecordPlanWithOptions returns the projected plan tree for one work item,
// optionally computing critical-path metrics and overlaying a saved baseline.
func (s *Service) RecordPlanWithOptions(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, options planningbiz.RecordPlanOptions) (planningbiz.RecordPlan, error) {
	var result planningbiz.RecordPlan
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, formAuthority, err := s.authorizePlanRecordRead(ctx, tx, actor, projectID, "record_plan.read")
		if err != nil {
			return err
		}
		activeOnly := actor.IsApplication()
		if err := access.requireRecordVisibility(ctx, recordID, activeOnly); err != nil {
			return err
		}
		root, err := lookupRecord(ctx, tx, actor.TenantID(), projectID, recordID, !activeOnly)
		if err != nil {
			return err
		}
		configRevision, canEdit := formAuthority.revision, formAuthority.canEdit && root.ArchivedAt == nil
		if canEdit {
			action, err := access.loadRecordActionAccess(ctx, root.ID)
			if err != nil {
				return err
			}
			canEdit, err = action.allows(ctx, access, root, action.policy.Update, false)
			if err != nil {
				return err
			}
		}
		var canReplaceSettings bool
		if root.ArchivedAt == nil {
			canReplaceSettings, err = access.canReplaceRecordPlanSettings(ctx)
			if err != nil {
				return err
			}
		}
		settings, err := loadRecordPlanSettingsProjection(ctx, tx, actor.TenantID(), projectID, recordID, canReplaceSettings)
		if err != nil {
			return err
		}
		records, truncated, err := selectRecordPlanRows(ctx, access, recordID)
		if err != nil {
			return err
		}
		extras, flow, err := projectRecordPlanActivities(ctx, access, root, settings)
		if err != nil {
			return err
		}
		var canPublishDirect *bool
		canEditDeliverables := canEdit
		if configuredRecordPlanDraftPermissions(flow) != nil {
			editDraft, allowed, err := recordPlanDraftPermissions(ctx, access, root, flow)
			if err != nil {
				return err
			}
			allowed = allowed && canEdit
			canPublishDirect = &allowed
			canEditDeliverables = canEdit && editDraft
		}
		if flow != nil && flow.NodeFlow != nil {
			if err := projectRecordPlanNodeDateAccess(ctx, access, root, *flow, extras); err != nil {
				return err
			}
		}
		var fullSettingsRevision *PlanSettingsRevision
		if canReplaceSettings {
			pin, err := access.loadRecordPlanSettingsPin(ctx, root.ID)
			if err != nil {
				return err
			}
			revision := pin.revision(access, root.ID, settings.Revision)
			fullSettingsRevision = &revision
		}
		projectedSettings := projectRecordPlanSettings(settings, extras, canEdit, fullSettingsRevision)
		rows := orderRecordPlanRows(recordID, records, extras)
		if err := projectRecordPlanPlannedDurations(ctx, tx, actor.TenantID(), projectID, rows); err != nil {
			return err
		}
		for index := range rows {
			row := &rows[index]
			if row.Kind == "node" && !row.NodeScheduleVisible {
				row.BaseDurationWorkdays = nil
				row.PlannedDurationWorkdays = nil
			}
		}
		if canEdit {
			if err := projectRecordPlanTaskEditAccess(ctx, access, rows, false); err != nil {
				return err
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
			return err
		}
		if err := projectRecordPlanDeliverableOptions(ctx, access, configRevision, canEditDeliverables, root, flow, rows); err != nil {
			return err
		}
		if err := projectGeneratedPlanDeliverables(ctx, access, root, flow, rows); err != nil {
			return err
		}
		var crossProjectPresets []configmodel.ProjectCrossProjectDateRulePreset
		if flow != nil && flow.NodeFlow != nil {
			visible := make(map[string]bool, len(extras))
			for _, row := range extras {
				if row.Kind == "node" && row.NodeScheduleVisible {
					visible[row.NodeID] = true
				}
			}
			for _, preset := range flow.NodeFlow.CrossProjectDateRulePresets {
				if visible[preset.NodeID] {
					crossProjectPresets = append(crossProjectPresets, preset)
				}
			}
		}
		dateRules, err := loadEffectiveRecordPlanDateRules(ctx, tx, actor.TenantID(), projectID, root.ID, flow, settings.DateRules)
		if err != nil {
			return err
		}
		var criticalPath *planningbiz.RecordPlanCriticalPath
		if options.CriticalPath {
			visibleRows := planRowsWithVisibleSchedule(rows)
			criticalPath, err = attachRecordPlanCriticalPath(ctx, access, root, truncated, visibleRows)
			if err != nil {
				return err
			}
			visibleByID := indexBy(visibleRows, func(row planningbiz.RecordPlanRow) string { return row.ID })
			for index := range rows {
				rows[index].CriticalPath = visibleByID[rows[index].ID].CriticalPath
			}
		}
		var baselineSummary *planningbiz.RecordPlanBaselineSummary
		var baselinePartial bool
		if options.BaselineID != "" {
			baseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, options.BaselineID)
			if err != nil {
				return err
			}
			copySummary := baseline.RecordPlanBaselineSummary
			baselineSummary = &copySummary
			baselinePartial = baseline.Partial
			byID := make(map[string]*planningbiz.Schedule, len(baseline.Rows))
			for _, baseRow := range baseline.Rows {
				if baseRow.Schedule != nil {
					byID[baseRow.ID] = planningmodel.CloneSchedule(baseRow.Schedule)
				}
			}
			for i := range rows {
				if sched, ok := byID[rows[i].ID]; ok && (rows[i].Kind != "node" || rows[i].NodeScheduleVisible) {
					rows[i].BaselineSchedule = sched
				}
			}
		}
		// The proof of another editor covers only the rows that they can see, so
		// it does not tell them that anything is hidden.
		if canEdit && !truncated && !actor.IsApplication() {
			calendar, err := loadTenantWorkCalendarTx(ctx, access.tx, access.tenantID())
			if err != nil {
				return err
			}
			if fullSettingsRevision != nil {
				err = access.projectScheduleRevisions(ctx, root.ID, rows, *fullSettingsRevision, calendar.Revision)
			} else if err = requireRecordSchedulePublication(ctx, access, root); err == nil {
				err = access.projectVisibleScheduleRevisions(ctx, root.ID, rows, calendar.Revision)
			} else if errs.HasCode(err, "record_plan_draft_publish_forbidden") {
				err = nil // The plan, or one further up, publishes its dates through a draft.
			}
			if err != nil {
				return err
			}
		}
		revision, err := projectRecordPlanPublicRevisions(ctx, access, root.ID, rows)
		if err != nil {
			return err
		}
		var pendingDateRules *planningbiz.RecordPlanPendingDateRules
		if pending := settings.PendingDateRules; pending != nil {
			pendingDateRules = &planningbiz.RecordPlanPendingDateRules{
				Since: pending.Since,
				NeedsReview: pending.InitialBindingRevision != pending.CurrentBindingRevision ||
					pending.InitialFlowRevision != pending.CurrentFlowRevision || pending.InitialFlowKey != pending.CurrentFlowKey,
				Revision: pending.Revision(actor.TenantID(), actor.MemberID(), projectID, recordID),
			}
		}
		result = planningbiz.RecordPlan{
			RecordID: recordID, RecordRevision: root.Revision, WorkItemRevision: revision, CanEdit: canEdit,
			CanPublishDirect: canPublishDirect,
			Settings:         projectedSettings, Rows: rows, Truncated: truncated,
			DateRules:                    projectRecordPlanDateRules(planRowsWithVisibleSchedule(rows), dateRules),
			DateRulesOverridden:          canReplaceSettings && settings.DateRules != nil,
			CrossProjectDateRulePresets:  crossProjectPresets,
			PendingCrossProjectDateRules: pendingDateRules,
			CriticalPath:                 criticalPath,
			Baseline:                     baselineSummary,
			BaselinePartial:              baselinePartial,
		}
		return nil
	})
	return result, err
}

// A move preview must not reveal a private draft or a restricted schedule.
func hasVisibleRecordPlan(ctx context.Context, access planAccess, root workitemmodel.Record, configRevision int64) (bool, error) {
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.tenantID(), access.projectID, root.ID)
	if err != nil {
		return false, err
	}
	if len(settings.Milestones) != 0 {
		return true, nil
	}
	if settings.Revision > 0 {
		full, err := access.canReplaceRecordPlanSettings(ctx)
		if err != nil || full {
			return full, err
		}
		if len(settings.NodeSchedules) != 0 {
			rows, flow, err := projectRecordPlanActivities(ctx, access, root, settings)
			if err != nil {
				return false, err
			}
			if flow != nil && flow.NodeFlow != nil {
				if err := projectRecordPlanNodeDateAccess(ctx, access, root, *flow, rows); err != nil {
					return false, err
				}
				if len(projectRecordPlanSettings(settings, rows, false, nil).NodeSchedules) != 0 {
					return true, nil
				}
			}
		}
	}
	if root.Termination != nil || root.Freeze != nil {
		return false, nil
	}
	var draft bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_plan_drafts
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3))`, access.tenantID(), access.projectID, root.ID).Scan(&draft)
	if err != nil || !draft {
		return false, err
	}
	scope, err := recordAuthorizationContext(access.tx, access.actor, access.projectID, "record_plan_draft.read")
	if err != nil {
		return false, err
	}
	authority, err := loadRecordPlanDraftAccess(ctx, scope, access, configRevision, root.ID, access.admin || access.projectEditor, false)
	if err != nil || !authority.canEdit {
		return false, err
	}
	if authority.canReset {
		return true, nil
	}
	state, err := authority.loadDraftState(ctx, false)
	return len(state.edits) > 0, err
}

func projectRecordPlanSettings(settings planningbiz.RecordPlanSettings, nodes []planningbiz.RecordPlanRow, canEdit bool, revision *PlanSettingsRevision) planningbiz.RecordPlanSettingsView {
	result := planningbiz.RecordPlanSettingsView{RecordPlanSettings: settings, FullRevision: revision}
	if revision == nil {
		result.Revision = 0
	}
	result.DateRules = nil
	result.NodeSchedules = make([]RecordPlanNodeSchedule, 0, len(settings.NodeSchedules))
	visible := make(map[string]bool, len(nodes))
	for index := range nodes {
		node := &nodes[index]
		if node.Kind != "node" {
			continue
		}
		visible[node.NodeID] = node.NodeScheduleVisible
		if !node.NodeScheduleVisible {
			node.Schedule = nil
			node.ActualStartAt = nil
			node.ActualEndAt = nil
		}
		if !canEdit {
			node.CanEditActivityDependencies = false
			node.CanEditDraftAssignees = false
		}
		if !canEdit || revision == nil {
			node.CanCoverTaskDates = false
			node.CanEditMilestoneDue = false
		}
	}
	for _, node := range settings.NodeSchedules {
		if visible[node.NodeID] {
			result.NodeSchedules = append(result.NodeSchedules, node)
		}
	}
	return result
}

func planRowsWithVisibleSchedule(rows []planningbiz.RecordPlanRow) []planningbiz.RecordPlanRow {
	visible := make([]planningbiz.RecordPlanRow, 0, len(rows))
	for _, row := range rows {
		if row.Kind != "node" || row.NodeScheduleVisible {
			visible = append(visible, row)
		}
	}
	return visible
}

func projectRecordPlanNodeDateAccess(ctx context.Context, access planAccess, root workitemmodel.Record, flow workitemmodel.RecordFlowSnapshot, rows []planningbiz.RecordPlanRow) error {
	definitions := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	var delegated, checkedDelegation bool
	for i := range rows {
		row := &rows[i]
		node, exists := definitions[row.NodeID]
		if !exists {
			continue
		}
		if node.Completion == workitemmodel.AutomaticNodeCompletion {
			row.NodeScheduleVisible = true
			row.CanEditActivityDependencies = true
			continue
		}
		allowed := !node.Restricted || access.admin || slices.Contains(row.AssigneeIDs, access.memberID())
		manualAssignment := !node.Milestone && node.AssigneeMode != workitemmodel.NodeAssigneeModeRoleLinked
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
		row.NodeScheduleVisible = allowed
		row.CanEditActivityDependencies = allowed
		row.CanCoverTaskDates = allowed && !node.Milestone
		row.CanEditMilestoneDue = allowed && node.Milestone
		row.CanEditDraftAssignees = manualAssignment && !access.actor.IsApplication() &&
			workitemmodel.EditableRecordNodeAssignees(node, root, flow, row.Status, access.admin || delegated)
	}
	return nil
}

func projectRecordPlanTaskEditAccess(ctx context.Context, access planAccess, rows []planningbiz.RecordPlanRow, lockGroups bool) error {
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
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT r.id, COALESCE(r.created_by_member_id, ''), kind.action_policy->'update', `+actorRecordActionRolesSQL+`
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, access.actor.TenantID(), access.projectID, ids, access.memberID())
	metadata, err := scanRows(_qRows, _qErr, func(row scanner) (taskUpdateAccess, error) {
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
	})
	if err != nil {
		return err
	}
	matchGroups := func(groups []string) (bool, error) { return access.matchesGroups(ctx, groups, lockGroups) }
	for _, item := range metadata {
		row := &rows[indexes[item.id]]
		record := workitemmodel.Record{AssigneeIDs: row.AssigneeIDs, RoleAssignments: make(map[string][]string, len(item.roles))}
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

func selectRecordPlanRows(ctx context.Context, access planAccess, rootID string) ([]planningbiz.RecordPlanRow, bool, error) {
	rows, err := access.tx.QueryContext(ctx, `WITH RECURSIVE plan_tree(id, parent_id) AS (
		SELECT r.id, NULL::uuid
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		UNION ALL
		SELECT child.id, parent.id
		FROM plan_tree parent
		CROSS JOIN LATERAL (
			SELECT r.id
			FROM tasks t JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,parent.id)
				AND r.id <> $3 AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
			ORDER BY t.id
			LIMIT $6
		) child
	), selected AS MATERIALIZED (
		SELECT id, parent_id FROM plan_tree LIMIT $6
	)
	SELECT r.id, r.revision, picked.parent_id, t.id IS NOT NULL, r.title, r.status,
		COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', ''), `+statussql.Color+`,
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
	) status ON true`, access.tenantID(), access.projectID, rootID,
		access.memberID(), access.admin, planningmodel.MaxRecordPlanDescendants+2)
	items, err := scanRows(rows, err, scanRecordPlanRow)
	if err != nil {
		return nil, false, err
	}
	return items, len(items) > planningmodel.MaxRecordPlanDescendants+1, nil
}

func scanRecordPlanRow(row scanner) (planningbiz.RecordPlanRow, error) {
	var result planningbiz.RecordPlanRow
	var ownerID sql.NullString
	var task bool
	var schedule planningbiz.Schedule
	var minutes, baseDuration sql.NullInt32
	var assignees, predecessors []byte
	err := row.Scan(&result.RecordID, &result.RecordRevision, &ownerID, &task, &result.Title, &result.Status, &result.StatusName,
		&result.StatusCategory, &result.StatusColor, &schedule.StartDate, &schedule.DueDate, &minutes, &baseDuration, &assignees, &predecessors)
	if err != nil {
		return planningbiz.RecordPlanRow{}, err
	}
	result.ID, result.Kind = planningmodel.RecordPlanRowID(result.RecordID), "work_item"
	if task {
		result.Kind = "task"
	}
	if ownerID.Valid {
		result.ParentID = planningmodel.RecordPlanRowID(ownerID.String)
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
		return planningbiz.RecordPlanRow{}, err
	}
	if err := json.Unmarshal(predecessors, &result.TaskDependencies); err != nil {
		return planningbiz.RecordPlanRow{}, err
	}
	for _, dependency := range result.TaskDependencies {
		result.PredecessorIDs = append(result.PredecessorIDs, planningmodel.RecordPlanRowID(dependency.PredecessorID))
	}
	return result, nil
}

func projectRecordPlanActivities(ctx context.Context, access planAccess, root workitemmodel.Record, settings planningbiz.RecordPlanSettings) ([]planningbiz.RecordPlanRow, *workitemmodel.RecordFlowSnapshot, error) {
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return nil, nil, err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.tenantID(), access.projectID, root.ID)
	if err != nil {
		return nil, nil, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return assembleRecordPlanActivities(root, settings, flow, workitemmodel.RecordNodeState{}, nil, nil), flow, nil
	}
	state, err := reader.LoadRecordNodeStateTx(ctx, access.tx, access.tenantID(), access.projectID, root.ID, flow.NodeFlow.Nodes)
	if err != nil {
		return nil, nil, err
	}
	var explicitAssignees map[string][]string
	var editors []string
	if slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.AssigneeMode == workitemmodel.NodeAssigneeModeDirect || node.AssigneeMode == workitemmodel.NodeAssigneeModeRoleScope
	}) {
		explicitAssignees, err = reader.LoadRecordNodeAssigneeSetsTx(ctx, access.tx, access.tenantID(), access.projectID, root.ID)
		if err != nil {
			return nil, nil, err
		}
		if len(explicitAssignees) > 0 {
			var selected []string
			for _, members := range explicitAssignees {
				selected = append(selected, members...)
			}
			editors, err = reader.RecordNodeAssignableEditorsTx(ctx, access.tx, access.tenantID(), access.projectID, root.ID, selected)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	return assembleRecordPlanActivities(root, settings, flow, state, explicitAssignees, editors), flow, nil
}

func assembleRecordPlanActivities(root workitemmodel.Record, settings planningbiz.RecordPlanSettings, flow *workitemmodel.RecordFlowSnapshot,
	state workitemmodel.RecordNodeState, explicitAssignees map[string][]string, editors []string,
) []planningbiz.RecordPlanRow {
	rootKey := planningmodel.RecordPlanRowID(root.ID)
	var activities []planningbiz.RecordPlanRow
	for _, milestone := range settings.Milestones {
		activities = append(activities, planningbiz.RecordPlanRow{
			ID: "milestone:" + root.ID + ":" + milestone.ID, ParentID: rootKey, RecordID: root.ID,
			MilestoneID: milestone.ID, Kind: "milestone", Title: milestone.Title,
			Schedule: &planningbiz.Schedule{StartDate: milestone.Date, DueDate: milestone.Date},
		})
	}
	if flow == nil || flow.NodeFlow == nil {
		return activities
	}
	attempts := state.CurrentAttempts()
	waiting := workitemmodel.RecordNodeWaitingForStart(*flow, state, attempts)
	schedules := indexBy(settings.NodeSchedules, func(item RecordPlanNodeSchedule) string { return item.NodeID })
	predecessors := make(map[string][]string)
	nodePrefix := "node:" + root.ID + ":"
	for _, edge := range flow.NodeFlow.Edges {
		predecessors[edge.To] = append(predecessors[edge.To], nodePrefix+edge.From)
	}
	for _, node := range flow.NodeFlow.Nodes {
		row := planningbiz.RecordPlanRow{
			ID: nodePrefix + node.ID, ParentID: rootKey, RecordID: root.ID, NodeID: node.ID,
			RecordRevision: root.Revision, Kind: "node", Title: node.Name, Status: workitemmodel.NodeInactive,
			BaseDurationWorkdays: node.BaseDurationWorkdays, IsMilestone: node.Milestone,
		}
		if item, ok := schedules[node.ID]; ok {
			row.Schedule = &item.Schedule
		}
		if index, ok := attempts[node.ID]; ok {
			attempt := state.Attempts[index]
			row.Status = attempt.State
			if attempt.State != workitemmodel.NodeSkipped {
				row.ActualStartAt, row.ActualEndAt = &attempt.OpenedAt, attempt.ClosedAt
			}
		} else if waiting[node.ID] {
			row.Status = workitemmodel.NodeWaiting
		}
		switch node.AssigneeMode {
		case workitemmodel.NodeAssigneeModeDirect, workitemmodel.NodeAssigneeModeRoleScope:
			if assigned := explicitAssignees[node.ID]; len(assigned) != 0 {
				row.AssigneeIDs = slices.Sorted(maps.Keys(workitemmodel.RecordNodeAssigneesFromEditors(root.RoleAssignments, node, assigned, editors)))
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

func orderRecordPlanRows(rootID string, records, extras []planningbiz.RecordPlanRow) []planningbiz.RecordPlanRow {
	rootKey := planningmodel.RecordPlanRowID(rootID)
	children := make(map[string][]planningbiz.RecordPlanRow)
	var root planningbiz.RecordPlanRow
	for _, record := range records {
		if record.ID == rootKey {
			root = record
		} else {
			children[record.ParentID] = append(children[record.ParentID], record)
		}
	}
	rows := make([]planningbiz.RecordPlanRow, 0, min(len(records), planningmodel.MaxRecordPlanDescendants+1)+len(extras))
	rows = append(rows, root)
	rows = append(rows, extras...)
	remaining := planningmodel.MaxRecordPlanDescendants
	var appendChildren func(string)
	appendChildren = func(parent string) {
		siblings := children[parent]
		slices.SortFunc(siblings, func(a, b planningbiz.RecordPlanRow) int {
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
	visible := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for i := range rows {
		rows[i].PredecessorIDs = slices.DeleteFunc(rows[i].PredecessorIDs, func(id string) bool {
			_, exists := visible[id]
			return !exists
		})
		rows[i].TaskDependencies = slices.DeleteFunc(rows[i].TaskDependencies, func(edge planningbiz.TaskDependency) bool {
			_, exists := visible[planningmodel.RecordPlanRowID(edge.PredecessorID)]
			return !exists
		})
	}
	return rows
}

type planDeliverableAnchor struct {
	record       workitemmodel.Record
	config       *configmodel.ProjectPlanDeliverables
	fieldDefs    map[string]configmodel.Field
	relationDefs map[string]configmodel.Relation
}

func loadPlanDeliverableAnchor(ctx context.Context, access planAccess, config *configmodel.ProjectDefinition, root workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot, row planningbiz.RecordPlanRow) (planDeliverableAnchor, error) {
	var result planDeliverableAnchor
	if row.Kind != "task" && row.Kind != "node" || row.IsMilestone {
		return result, nil
	}
	if row.Kind == "node" {
		if flow == nil || flow.NodeFlow == nil {
			return result, nil
		}
		i := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == row.NodeID })
		if i < 0 || flow.NodeFlow.Nodes[i].PlanDeliverables == nil {
			return result, nil
		}
		if err := validateRecordTaskOwnerNode(ctx, access, root, row.NodeID, false); err != nil {
			return result, err
		}
		result.config, result.record = flow.NodeFlow.Nodes[i].PlanDeliverables, root
	} else {
		record, err := findRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, row.RecordID)
		if err != nil {
			return result, err
		}
		result.record = record
	}
	if config == nil {
		result.config = nil
		return result, nil
	}
	kind, err := workitemmodel.ConfiguredProjectType(*config, result.record.TypeID)
	if err != nil {
		return result, err
	}
	if row.Kind == "task" {
		result.config = kind.PlanDeliverables
	}
	if result.config == nil {
		return result, nil
	}
	result.fieldDefs = workitemmodel.ProjectTypeFields(*config, kind)
	result.relationDefs = indexBy(config.Relations, func(relation configmodel.Relation) string { return relation.ID })
	return result, nil
}

func (anchor planDeliverableAnchor) field(id string) (configmodel.Field, bool) {
	field := anchor.fieldDefs[id]
	return field, field.ID != "" && field.Kind != formulaFieldKind && slices.Contains(anchor.config.FieldIDs, id)
}

func (anchor planDeliverableAnchor) relation(port configmodel.ProjectPlanDeliverableRelation) (configmodel.Relation, bool) {
	relation := anchor.relationDefs[port.RelationID]
	return relation, slices.Contains(anchor.config.Relations, port) && planDeliverableRelationApplies(port, relation, anchor.record.TypeID)
}

func isUnavailablePlanDeliverable(err error) bool {
	var domain *errs.Error
	return errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)
}

func loadVisiblePlanDeliverableTargets(ctx context.Context, access planAccess, anchorID string, port configmodel.ProjectPlanDeliverableRelation) ([]crossspacemodel.RecordLinkEndpoint, error) {
	var _qRows *sql.Rows
	var _qErr error
	if port.Direction == recordLinkInbound {
		_qRows, _qErr = access.tx.QueryContext(ctx, `SELECT r.id,r.type_id,r.title,r.status,r.revision FROM record_links l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.target_id = $5 AND anchor.deleted_at IS NULL AND r.archived_at IS NULL
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
				(anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
			AND `+authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))+`)) AND l.relation_id=$6 ORDER BY r.id LIMIT $7`,
			access.actor.TenantID(), access.projectID, access.memberID(), access.admin, anchorID, port.RelationID, maxPlanDeliverableTargets+1)
	} else {
		_qRows, _qErr = access.tx.QueryContext(ctx, `SELECT r.id,r.type_id,r.title,r.status,r.revision FROM record_links l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.source_id = $5 AND anchor.deleted_at IS NULL AND r.archived_at IS NULL
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
				(r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
			AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))+`)) AND l.relation_id=$6 ORDER BY r.id LIMIT $7`,
			access.actor.TenantID(), access.projectID, access.memberID(), access.admin, anchorID, port.RelationID, maxPlanDeliverableTargets+1)
	}
	return scanRows(_qRows, _qErr, func(row scanner) (crossspacemodel.RecordLinkEndpoint, error) {
		var target crossspacemodel.RecordLinkEndpoint
		err := row.Scan(&target.ID, &target.TypeID, &target.Title, &target.Status, &target.Revision)
		return target, err
	})
}

func projectRecordPlanDeliverableOptions(ctx context.Context, access planAccess, revision int64, canEdit bool, root workitemmodel.Record,
	flow *workitemmodel.RecordFlowSnapshot, rows []planningbiz.RecordPlanRow,
) error {
	definition, err := loadProjectDefinitionSnapshot(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return err
	}
	var configuredTypes []string
	for _, kind := range definition.Types {
		if kind.IsTask && kind.PlanDeliverables != nil {
			configuredTypes = append(configuredTypes, kind.ID)
		}
	}
	var tasks map[string]struct{}
	if len(configuredTypes) != 0 {
		var candidates []string
		for _, row := range rows {
			if row.Kind == "task" {
				candidates = append(candidates, row.RecordID)
			}
		}
		_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id) = ($1,$2) AND id=ANY($3::uuid[]) AND type_id=ANY($4::text[])`, access.actor.TenantID(), access.projectID, candidates, configuredTypes)
		ids, err := scanRows(_qRows, _qErr, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return err
		}
		tasks = make(map[string]struct{}, len(ids))
		for _, id := range ids {
			tasks[id] = struct{}{}
		}
	}
	for i := range rows {
		row := &rows[i]
		if _, enabled := tasks[row.RecordID]; row.Kind != "node" && !enabled {
			continue
		}
		anchor, err := loadPlanDeliverableAnchor(ctx, access, &definition, root, flow, *row)
		if isUnavailablePlanDeliverable(err) {
			continue
		}
		if err != nil {
			return err
		}
		if anchor.config == nil {
			continue
		}
		editable := canEdit && (row.Kind == "node" || row.CanEditTaskDependencies)
		options, err := anchor.options(ctx, access, editable)
		if err != nil {
			return err
		}
		row.PlanDeliverables = options
	}
	return nil
}

func (anchor planDeliverableAnchor) options(ctx context.Context, access planAccess, editable bool) (*planningbiz.RecordPlanDeliverableOptions, error) {
	result := &planningbiz.RecordPlanDeliverableOptions{}
	policies, err := access.fieldPolicies(ctx, anchor.record.TypeID)
	if err != nil {
		return nil, err
	}
	for _, id := range anchor.config.FieldIDs {
		field, configured := anchor.field(id)
		policy, exists := policies[id]
		if !configured || !exists {
			continue
		}
		canRead, err := access.allowsField(ctx, anchor.record, policy.read, false)
		if err != nil {
			return nil, err
		}
		if !canRead {
			continue
		}
		canWrite, err := access.allowsField(ctx, anchor.record, policy.write, false)
		if err != nil {
			return nil, err
		}
		field.ReadRoleIDs, field.WriteRoleIDs, field.ReadGroupIDs, field.WriteGroupIDs = nil, nil, nil, nil
		result.Fields = append(result.Fields, planningbiz.RecordPlanDeliverableField{Field: field, Value: anchor.record.Values[id], CanEdit: editable && canWrite})
	}
	for _, port := range anchor.config.Relations {
		relation, configured := anchor.relation(port)
		if !configured {
			continue
		}
		targets, err := loadVisiblePlanDeliverableTargets(ctx, access, anchor.record.ID, port)
		if err != nil {
			return nil, err
		}
		if len(targets) > maxPlanDeliverableTargets {
			continue
		}
		name, typeID := relation.Name, relation.TargetTypeID
		if port.Direction == recordLinkInbound {
			name, typeID = relation.ReverseName, relation.SourceTypeID
		}
		result.Relations = append(result.Relations, planningbiz.RecordPlanDeliverableRelation{
			ProjectPlanDeliverableRelation: port, Name: name, TargetTypeID: typeID, Targets: targets, CanEdit: editable,
		})
	}
	if len(result.Fields)+len(result.Relations) == 0 {
		return nil, nil
	}
	return result, nil
}

func projectGeneratedPlanDeliverables(ctx context.Context, access planAccess, root workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot, rows []planningbiz.RecordPlanRow) error {
	var definitions map[string]configmodel.ProjectWorkflowNode
	if flow != nil && flow.NodeFlow != nil {
		definitions = indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	}
	rowIndexes := make(map[planningmodel.PlanActivityEndpoint]int)
	sourceIDs := make([]string, 0, len(rows))
	nodeIDs := make([]string, 0, len(rows))
	for i, row := range rows {
		if row.Kind != "task" && row.Kind != "node" {
			continue
		}
		if row.Kind == "node" && definitions[row.NodeID].Restricted && !access.admin {
			if err := validateRecordTaskOwnerNode(ctx, access, root, row.NodeID, false); err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) && domain.Code == "record_node_task_not_found" {
					continue
				}
				return err
			}
		}
		rowIndexes[planningmodel.PlanActivityEndpoint{RecordID: row.RecordID, NodeID: row.NodeID}] = i
		sourceIDs = append(sourceIDs, row.RecordID)
		nodeIDs = append(nodeIDs, row.NodeID)
	}
	if len(sourceIDs) == 0 {
		return nil
	}
	type entry struct {
		planningmodel.PlanActivityEndpoint
		planningbiz.RecordPlanGeneratedDeliverable
		trimmed             bool
		visible             bool
		conclusionCompleted bool
		restrictedNode      []byte
	}
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT source.id, g.source_node_id, g.binding_id, g.source_config_revision,
			r.id, r.type_id, r.title, r.status, COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', ''), g.requires_completion,
			g.element_key, g.require_conclusion, g.conclusion_node_id, g.binding_state='trimmed',
			CASE WHEN g.binding_state='trimmed' THEN (TRUE AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+`)
				ELSE (TRUE AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`) END,
			g.binding_state='attached' AND r.archived_at IS NOT NULL,
		CASE WHEN element_node.definition->>'restricted'='true' THEN element_node.definition END,
			element.node_id IS NOT NULL, COALESCE(element.completed, false), COALESCE(element.node_id, ''), COALESCE(element_node.definition->>'name', ''),
			COALESCE(element.conclusion->>'optionId', ''), COALESCE(element_option.definition->>'name', ''),
			COALESCE(element.conclusion->>'outcome', ''), COALESCE((element.conclusion->>'blocked')::boolean, false)
		FROM (SELECT r.tenant_id, r.project_id, r.id, selected.node_id, r.config_revision, r.flow_config_revision, r.flow_key,
			`+planningtx.RecordWorkflowEpochForRecordSQL+` AS workflow_epoch
			FROM records r JOIN unnest($3::uuid[],$4::text[]) AS selected(record_id,node_id) ON selected.record_id=r.id
			WHERE (r.tenant_id,r.project_id)=($1,$2)) source
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id,g.source_node_id)
			= (source.tenant_id,source.project_id,source.id,source.node_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = (g.tenant_id,g.project_id,g.deliverable_id)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			= (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN project_record_flows conclusion_flow
			ON (conclusion_flow.tenant_id,conclusion_flow.project_id,conclusion_flow.config_revision,conclusion_flow.type_id,conclusion_flow.flow_key)
			= (r.tenant_id,r.project_id,g.conclusion_flow_config_revision,r.type_id,g.conclusion_workflow_id)
		LEFT JOIN LATERAL (
			SELECT status_definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
			WHERE status_definition->>'id'=r.status LIMIT 1
		) status ON true
		LEFT JOIN LATERAL (
			SELECT attempt.node_id, attempt.snapshot->'conclusion' AS conclusion, attempt.snapshot->>'state'='completed' AS completed
			FROM record_node_attempts attempt
			WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
					= (r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
				AND `+currentPlanDeliverableConclusionPinSQL+`
				AND jsonb_typeof(attempt.snapshot->'conclusion') = 'object'
		) element ON true
		LEFT JOIN LATERAL (
			SELECT definition FROM jsonb_array_elements(COALESCE(conclusion_flow.snapshot->'nodeFlow'->'nodes', '[]'::jsonb)) AS node(definition)
			WHERE definition->>'id' = g.conclusion_node_id LIMIT 1
		) element_node ON true
		LEFT JOIN LATERAL (
			SELECT definition FROM jsonb_array_elements(COALESCE(element_node.definition->'conclusion'->'options', '[]'::jsonb)) AS option(definition)
			WHERE definition->>'id' = element.conclusion->>'optionId' LIMIT 1
		) element_option ON true
		WHERE g.binding_state IN ('attached','trimmed')
			AND ((g.source_node_id='' AND g.source_config_revision=source.config_revision)
				OR (g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
					=(source.flow_config_revision,source.flow_key,source.workflow_epoch)))
		ORDER BY source.id, g.source_node_id, g.binding_id`, access.actor.TenantID(), access.projectID, sourceIDs, nodeIDs, access.memberID(), access.admin)
	items, err := scanRows(_qRows, _qErr, func(row scanner) (entry, error) {
		var item entry
		var conclusion RecordPlanDeliverableConclusion
		var concluded bool
		err := row.Scan(&item.PlanActivityEndpoint.RecordID, &item.NodeID, &item.BindingID, &item.SourceConfigRevision,
			&item.RecordPlanGeneratedDeliverable.RecordID, &item.TypeID, &item.Title, &item.Status, &item.StatusName, &item.StatusCategory, &item.RequireCompletion,
			&item.ElementKey, &item.RequireConclusion, &item.ConclusionNodeID, &item.trimmed, &item.visible, &item.Archived, &item.restrictedNode,
			&concluded, &item.conclusionCompleted, &conclusion.NodeID, &conclusion.NodeName, &conclusion.OptionID, &conclusion.OptionName,
			&conclusion.Outcome, &conclusion.Blocked)
		if concluded {
			item.Conclusion = &conclusion
		}
		return item, err
	})
	if err != nil {
		return err
	}
	for _, item := range items {
		index, eligible := rowIndexes[item.PlanActivityEndpoint]
		if !eligible {
			continue
		}
		row := &rows[index]
		if item.visible && item.trimmed {
			var err error
			item.visible, err = followerRecycleLinkVisible(ctx, access, item.RecordPlanGeneratedDeliverable.RecordID)
			if err != nil {
				return err
			}
		}
		if !item.visible {
			continue
		}
		canReadConclusion := true
		if len(item.restrictedNode) > 0 && !access.admin {
			if item.trimmed || item.Archived {
				canReadConclusion = false
			} else {
				var node configmodel.ProjectWorkflowNode
				if err := json.Unmarshal(item.restrictedNode, &node); err != nil {
					return err
				}
				var err error
				canReadConclusion, err = memberNotificationNodeLinkVisible(ctx, access, item.RecordPlanGeneratedDeliverable.RecordID, node)
				if err != nil {
					return err
				}
			}
		}
		if canReadConclusion || item.trimmed || item.Archived {
			item.GateState = generatedPlanDeliverableGateState(item.RecordPlanGeneratedDeliverable, item.trimmed, item.conclusionCompleted)
		}
		if !canReadConclusion {
			item.Conclusion, item.RequireConclusion, item.ConclusionNodeID = nil, "", ""
		}
		row.GeneratedDeliverables = append(row.GeneratedDeliverables, item.RecordPlanGeneratedDeliverable)
	}
	for entry, index := range rowIndexes {
		row := &rows[index]
		if row.Kind != "node" {
			continue
		}
		node := definitions[entry.NodeID]
		count := 0
		if node.PlanDeliverables != nil {
			count = len(node.PlanDeliverables.Generate)
		}
		if len(row.GeneratedDeliverables) > 0 || count > 0 {
			summarizeGeneratedPlanDeliverables(row)
		}
	}
	return nil
}

func generatedPlanDeliverableGateState(item planningbiz.RecordPlanGeneratedDeliverable, trimmed, conclusionCompleted bool) string {
	if trimmed {
		return planningmodel.PlanDeliverableGateTrimmed
	}
	if item.Archived {
		return planningmodel.PlanDeliverableGateUnmet
	}
	if item.StatusCategory != "done" {
		return planningmodel.PlanDeliverableGatePending
	}
	if item.RequireConclusion == "" {
		return planningmodel.PlanDeliverableGateSatisfied
	}
	if !conclusionCompleted || item.Conclusion == nil || item.Conclusion.Outcome == "" {
		return planningmodel.PlanDeliverableGatePending
	}
	if planDeliverableConclusionAccepts(item.RequireConclusion, item.Conclusion.Outcome) {
		return planningmodel.PlanDeliverableGateSatisfied
	}
	return planningmodel.PlanDeliverableGateUnmet
}

func summarizeGeneratedPlanDeliverables(row *planningbiz.RecordPlanRow) {
	total, satisfied, blocking := len(row.GeneratedDeliverables), 0, 0
	for _, item := range row.GeneratedDeliverables {
		switch item.GateState {
		case planningmodel.PlanDeliverableGateSatisfied:
			satisfied++
		case planningmodel.PlanDeliverableGatePending, planningmodel.PlanDeliverableGateUnmet:
			if item.RequireCompletion {
				blocking++
			}
		}
	}
	row.ElementsTotal, row.ElementsSatisfied, row.ElementsBlocking = &total, &satisfied, &blocking
}
