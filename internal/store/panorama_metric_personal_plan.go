package store

import (
	"context"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configengine"
)

type panoramaNodePersonalPlanMode struct {
	nodeID string
	mode   string
	pin    string
}

type panoramaNodePersonalPlanCandidate struct {
	node         ProjectWorkflowNode
	mode         panoramaNodePersonalPlanMode
	baseline     *Schedule
	owner        bool
	taskPlan     bool
	canEmitBlank bool
	knownEmpty   bool
}

func projectPanoramaMetricPersonalPlans(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow, remaining int) ([]panoramaMetricObjectRow, error) {
	return projectPanoramaNodePlans(ctx, access, parent, remaining, false, false, nil)
}

func projectPanoramaMetricPersonalWorkload(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow,
	remaining int, includeBlank bool, nodeIDs []string,
) ([]panoramaMetricObjectRow, error) {
	return projectPanoramaNodePlans(ctx, access, parent, remaining, true, includeBlank, nodeIDs)
}

func projectPanoramaNodePlans(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow,
	remaining int, workload, includeBlank bool, nodeIDs []string,
) ([]panoramaMetricObjectRow, error) {
	tx, tenantID, projectID, recordID := access.tx, access.actor.TenantID, access.projectID, parent.RecordID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	nodes := panoramaSelectedWorkloadNodes(flow.NodeFlow.Nodes, nodeIDs)
	modes, err := loadPanoramaNodePersonalPlanModes(ctx, access, recordID, nodes, workload)
	if err != nil || len(modes) == 0 {
		return nil, err
	}
	record, err := findRecord(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	sets, err := loadPanoramaPlanAssigneeSets(ctx, access, recordID, nodes, modes)
	if err != nil {
		return nil, err
	}
	candidates, err := preparePanoramaNodePersonalPlanCandidates(ctx, access, record, nodes, modes, sets, workload, includeBlank)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	var statuses map[string]string
	if record.Status != flow.NodeFlow.CompletedStatusID && slices.ContainsFunc(candidates, func(candidate panoramaNodePersonalPlanCandidate) bool {
		return candidate.canEmitBlank
	}) {
		statuses, err = loadPanoramaNodePlanStatuses(ctx, access, record, *flow)
		if err != nil {
			return nil, err
		}
	}
	var ownerNodes []ProjectWorkflowNode
	for _, candidate := range candidates {
		if candidate.mode.mode != NodeScheduleModePerPerson && !candidate.knownEmpty {
			ownerNodes = append(ownerNodes, candidate.node)
		}
	}
	editors, err := loadPanoramaNodePlanEditors(ctx, access, record, ownerNodes, sets)
	if err != nil {
		return nil, err
	}
	var rows []panoramaMetricObjectRow
	memberID := access.memberID()
	for _, candidate := range candidates {
		node, mode := candidate.node, candidate.mode
		canEmitBlank := candidate.canEmitBlank && statuses[node.ID] == nodeActive
		if candidate.knownEmpty && !canEmitBlank {
			continue
		}
		var owners []string
		if mode.mode != NodeScheduleModePerPerson && !candidate.knownEmpty {
			owners = editors.owners(record, node, sets[node.ID])
		}
		var schedule *Schedule
		var components []Schedule
		var residual bool
		switch {
		case candidate.knownEmpty:
			// A prequalified owner has neither baseline nor visible task schedule.
		case workload:
			schedule, components, residual, err = projectPanoramaNodeWorkload(ctx, access, recordID, candidate, owners)
		case mode.mode == NodeScheduleModePerPerson:
			schedule, err = loadPanoramaOwnNodeSchedule(ctx, access, recordID, node.ID)
		default:
			_, schedule, _, err = projectRecordNodeDynamicPlan(ctx, access, recordID, node.ID, candidate.baseline, owners)
		}
		if err != nil {
			return nil, err
		}
		if schedule == nil && !canEmitBlank {
			continue
		}
		if len(rows) >= remaining {
			return nil, panoramaMetricObjectsLimit()
		}
		row := parent
		row.NodeID, row.Name, row.MemberID = node.ID, node.Name, memberID
		row.personalPlanScope = mode.pin + ":" + mode.mode
		row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes = schedule.Columns()
		row.personalWorkloadSchedules = components
		row.personalWorkloadHasResidual = residual
		row.personalWorkloadResidualSynthetic = residual && mode.mode != NodeScheduleModePerPerson && !candidate.owner
		row.workloadUnscheduled = schedule == nil
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, populatePanoramaNodePlanStatuses(ctx, access, record, *flow, rows, statuses)
}

func loadPanoramaNodePlanStatuses(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot) (map[string]string, error) {
	state, err := loadRecordNodeState(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, flow.NodeFlow.Nodes)
	if err != nil {
		return nil, err
	}
	projection := projectRecordNodeFlow(record, flow, state)
	statuses := make(map[string]string, len(projection.Nodes))
	for _, node := range projection.Nodes {
		statuses[node.NodeID] = node.State
	}
	return statuses, nil
}

func populatePanoramaNodePlanStatuses(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot,
	rows []panoramaMetricObjectRow, statuses map[string]string,
) error {
	if statuses == nil {
		var err error
		statuses, err = loadPanoramaNodePlanStatuses(ctx, access, record, flow)
		if err != nil {
			return err
		}
	}
	for i := range rows {
		rows[i].Status = statuses[rows[i].NodeID]
	}
	return nil
}

func loadPanoramaOwnNodeSchedule(ctx context.Context, access recordAccess, recordID, nodeID string) (*Schedule, error) {
	entries, err := loadRecordNodePlanContributions(ctx, access, recordID, nodeID, []string{access.memberID()})
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	return &entries[0].schedule, nil
}

func preparePanoramaNodePersonalPlanCandidates(ctx context.Context, access recordAccess, record Record, nodes []ProjectWorkflowNode,
	modes map[string]panoramaNodePersonalPlanMode, sets map[string][]string, workload, includeBlank bool,
) ([]panoramaNodePersonalPlanCandidate, error) {
	var taskNodeIDs []string
	for _, node := range nodes {
		if mode, included := modes[node.ID]; included && (workload || mode.mode == NodeScheduleModeDynamic) {
			taskNodeIDs = append(taskNodeIDs, node.ID)
		}
	}
	taskPlans, err := loadPanoramaCallerNodeTaskPlans(ctx, access, record.ID, taskNodeIDs)
	if err != nil {
		return nil, err
	}
	memberID := access.memberID()
	var callerEditor []string
	if access.admin || access.projectEditor {
		// Source access already verified active explicit project membership, and
		// this parent passed the same record ACL as assignable node editors.
		callerEditor = []string{memberID}
	}
	var settings *RecordPlanSettings
	var candidates []panoramaNodePersonalPlanCandidate
	for _, node := range nodes {
		mode, included := modes[node.ID]
		if !included {
			continue
		}
		owner := recordNodeAssigneesFromEditors(record.RoleAssignments, node, sets[node.ID], callerEditor)[memberID]
		hasTaskEstimate, hasTaskPlan := taskPlans[node.ID]
		if !owner && !hasTaskPlan {
			continue
		}
		readable, err := canReadRecordManualNode(ctx, access, record, node, owner)
		if err != nil {
			return nil, err
		}
		if !readable {
			continue
		}
		candidate := panoramaNodePersonalPlanCandidate{node: node, mode: mode, owner: owner, taskPlan: hasTaskPlan,
			canEmitBlank: includeBlank && owner && node.TrackUnscheduled}
		if mode.mode == NodeScheduleModePerPerson {
			candidates = append(candidates, candidate)
			continue
		}
		if settings == nil {
			loaded, err := loadRecordPlanSettings(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
			if err != nil {
				return nil, err
			}
			settings = &loaded
		}
		candidate.baseline = recordNodePlanBaseline(*settings, node.ID)
		if owner && !hasTaskEstimate && (!workload || !hasTaskPlan) {
			// Owners' dynamic node schedules need baseline dates or a known
			// estimate. Workload also preserves their own task-only dates.
			start, due, estimate := candidate.baseline.Columns()
			if start == "" && due == "" && estimate == nil {
				if !candidate.canEmitBlank {
					continue
				}
				candidate.knownEmpty = true
			}
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

// The grouped result records only whether the caller's own visible tasks can
// provide a schedule. Allocation still uses every visible task on admitted nodes.
func loadPanoramaCallerNodeTaskPlans(ctx context.Context, access recordAccess, recordID string, nodeIDs []string) (map[string]bool, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT binding.owner_node_id, bool_or(task.estimate_minutes IS NOT NULL)
		FROM records r JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		JOIN record_assignees assignee ON (assignee.tenant_id,assignee.project_id,assignee.record_id,assignee.member_id)=
			(task.tenant_id,task.project_id,task.id,$5)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND binding.owner_node_id=ANY($4::text[])
		AND task.archived_at IS NULL AND (task.planned_start_date IS NOT NULL OR task.planned_due_date IS NOT NULL OR task.estimate_minutes IS NOT NULL)
		AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+` GROUP BY binding.owner_node_id`,
		access.actor.TenantID, access.projectID, recordID, nodeIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plans := make(map[string]bool)
	for rows.Next() {
		var id string
		var hasEstimate bool
		if err := rows.Scan(&id, &hasEstimate); err != nil {
			return nil, err
		}
		plans[id] = hasEstimate
	}
	return plans, rows.Err()
}

func loadPanoramaPlanAssigneeSets(ctx context.Context, access recordAccess, recordID string, nodes []ProjectWorkflowNode,
	modes map[string]panoramaNodePersonalPlanMode,
) (map[string][]string, error) {
	if !slices.ContainsFunc(nodes, func(node ProjectWorkflowNode) bool {
		return modes[node.ID].mode != "" && configengine.EffectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked
	}) {
		return nil, nil
	}
	return loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
}

type panoramaNodePlanEditors struct {
	linked, manual []string
}

func (editors panoramaNodePlanEditors) owners(record Record, node ProjectWorkflowNode, explicit []string) []string {
	relevant := editors.manual
	if configengine.EffectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
		relevant = editors.linked
	}
	return slices.Sorted(maps.Keys(recordNodeAssigneesFromEditors(record.RoleAssignments, node, explicit, relevant)))
}

func loadPanoramaNodePlanEditors(ctx context.Context, access recordAccess, record Record, nodes []ProjectWorkflowNode,
	sets map[string][]string,
) (panoramaNodePlanEditors, error) {
	var linkedMembers, manualMembers []string
	for _, node := range nodes {
		if configengine.EffectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
			for _, role := range node.RoleIDs {
				linkedMembers = append(linkedMembers, record.RoleAssignments[role]...)
			}
		} else {
			manualMembers = append(manualMembers, sets[node.ID]...)
		}
	}
	var editors panoramaNodePlanEditors
	var err error
	if len(linkedMembers) != 0 {
		slices.Sort(linkedMembers)
		editors.linked, err = recordNodeProjectEditors(ctx, access.tx, access.actor.TenantID, access.projectID, slices.Compact(linkedMembers))
		if err != nil {
			return panoramaNodePlanEditors{}, err
		}
	}
	if len(manualMembers) != 0 {
		slices.Sort(manualMembers)
		editors.manual, err = recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, slices.Compact(manualMembers))
		if err != nil {
			return panoramaNodePlanEditors{}, err
		}
	}
	return editors, nil
}

func loadPanoramaNodePersonalPlanModes(ctx context.Context, access recordAccess, recordID string, definitions []ProjectWorkflowNode, workload bool) (map[string]panoramaNodePersonalPlanMode, error) {
	var nodeIDs, configuredModes []string
	for _, node := range definitions {
		if recordNodeSupportsPersonalPlan(node) {
			nodeIDs = append(nodeIDs, node.ID)
			configuredModes = append(configuredModes, configengine.EffectiveNodeScheduleMode(node))
		}
	}
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	allowedModes := []string{NodeScheduleModePerPerson, NodeScheduleModeDynamic}
	if workload {
		allowedModes = append(allowedModes, NodeScheduleModeNodeTotal)
	}
	// Resolve the head for each node in the current workflow epoch. Its latest
	// revision may belong to another member and is never projected into the row.
	modes, err := queryRows(ctx, access.tx, func(row scanner) (panoramaNodePersonalPlanMode, error) {
		var mode panoramaNodePersonalPlanMode
		err := row.Scan(&mode.nodeID, &mode.mode, &mode.pin)
		return mode, err
	}, `WITH record_pin AS MATERIALIZED (
		SELECT r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.type_id,r.flow_key,
			`+recordWorkflowEpochForRecordSQL+` AS workflow_epoch FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL
	)
	SELECT selected.node_id, COALESCE(head.mode,selected.configured_mode),
		jsonb_build_array(r.flow_config_revision,r.type_id,r.flow_key,r.workflow_epoch)::text
	FROM record_pin r CROSS JOIN unnest($4::text[],$5::text[]) selected(node_id,configured_mode)
	LEFT JOIN LATERAL (
		SELECT p.mode FROM record_node_personal_plan_revisions p WHERE `+recordNodePersonalPlanFlowMatch+`
		AND p.workflow_epoch=r.workflow_epoch AND p.node_id=selected.node_id ORDER BY p.revision DESC LIMIT 1
	) head ON true
	WHERE COALESCE(head.mode,selected.configured_mode)=ANY($6::text[])`,
		access.actor.TenantID, access.projectID, recordID, nodeIDs, configuredModes, allowedModes)
	return indexBy(modes, func(mode panoramaNodePersonalPlanMode) string { return mode.nodeID }), err
}
