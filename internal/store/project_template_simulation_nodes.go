package store

import (
	"maps"
	"slices"
	"strings"
)

func validateTemplateSimulationNodeAssignees(flow *SpaceNodeFlow, roles, assignments map[string][]string) error {
	if len(assignments) == 0 {
		return nil
	}
	invalidSample := func() error {
		return invalid("invalid_template_simulation_node_assignees", "样例负责人须分配到当前流程的独立负责人节点，并符合节点的角色范围")
	}
	if flow == nil || len(assignments) > len(flow.Nodes) {
		return invalidSample()
	}
	nodes := indexBy(flow.Nodes, func(node SpaceWorkflowNode) string { return node.ID })
	for id, members := range assignments {
		node := nodes[id]
		mode := effectiveNodeAssigneeMode(node)
		if node.ID == "" || node.Completion == automaticNodeCompletion || mode == NodeAssigneeModeRoleLinked ||
			members == nil || !validSpaceIDs(members, 50) {
			return invalidSample()
		}
		if mode == NodeAssigneeModeRoleScope {
			for _, member := range members {
				if !containsNodeRole(node.RoleIDs, roles, member) {
					return invalidSample()
				}
			}
		}
	}
	return nil
}

func templateSimulationNodeStep(record *Record, flow recordFlowSnapshot, fields map[string]Field, state *recordNodeState,
	step TemplateSimulationStep, sampleAssignees []string, deliverables templateSimulationDeliverables) error {
	if step.TargetStatusID != "" {
		return invalid("invalid_node_action", "节点流操作请指定节点，无需填写目标状态")
	}
	if step.Action != "confirm" && step.Action != "return" {
		return invalid("invalid_node_action", "请选择确认或退回操作")
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node SpaceWorkflowNode) bool { return node.ID == step.NodeID })
	if nodeIndex < 0 {
		return missing("node_not_found", "节点不存在")
	}
	node := flow.NodeFlow.Nodes[nodeIndex]
	if node.Completion == automaticNodeCompletion {
		if node.AutoCompleteOnDeliverables {
			return invalid("node_automatic_completion_required", "请在模拟样例中选择该节点已完成的交付物")
		}
		return invalid("node_automatic_completion_required", "自动完成节点由联动规则处理，模拟中不可手动操作")
	}
	next := state
	if deliverables.taskBlocked {
		next = &recordNodeState{Attempts: slices.Clone(state.Attempts)}
	}
	values := record.Values
	current := next.currentAttempts()
	index, exists := current[node.ID]
	if !exists || next.Attempts[index].State != nodeActive {
		return conflict("node_not_active", "只有进行中的节点可执行此操作")
	}
	attempt := &next.Attempts[index]
	if deliverables.taskBlocked {
		attempt.Votes = slices.Clone(attempt.Votes)
	}
	input := RecordNodeActionInput{Revision: record.Revision, Attempt: attempt.Attempt, Action: step.Action,
		TargetNodeID: step.TargetNodeID, Reason: strings.TrimSpace(step.Reason), Values: step.Values,
		ConclusionID: step.ConclusionID, Comment: strings.TrimSpace(step.Comment), OverallConclusionID: step.OverallConclusionID}
	if err := validateRecordNodeAction(input); err != nil {
		return err
	}
	eligible := make(map[string]bool)
	allRolesAssigned := true
	if effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
		for _, roleID := range node.RoleIDs {
			members := record.RoleAssignments[roleID]
			allRolesAssigned = allRolesAssigned && len(members) > 0
			for _, memberID := range members {
				eligible[memberID] = true
			}
		}
	} else {
		for _, memberID := range sampleAssignees {
			eligible[memberID] = true
		}
	}
	if !eligible[step.ActorID] {
		return recordNodeOwnerRequired(node)
	}
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	if input.Action == "return" {
		if err := graph.markReturn(next, current, index, node, step.ActorID, input); err != nil {
			return err
		}
		now := nodeActionTime()
		graph.invalidateReturnPath(next, current, input.TargetNodeID, now)
		graph.advanceWithStartGate(next, current, now, presetNodeStartBlocks(*flow.NodeFlow, *next, current))
	} else {
		if err := checkTemplateSimulationFieldWrites(*record, step.ActorID, fields, input.Values); err != nil {
			return err
		}
		if node.Completion == "all" && !allRolesAssigned {
			return recordNodeRoleUnassigned()
		}
		now := nodeActionTime()
		alreadyConfirmed, complete, conclusion, err := checkRecordNodeConfirmation(*attempt, node, step.ActorID, eligible, input, false, now)
		if err != nil {
			return err
		}
		branchValues := record.Values
		if complete {
			if !templateSimulationNodeFinishReady(*flow.NodeFlow, *next, current, node.ID) {
				return conflict("plan_activity_predecessors_incomplete_for_finish", "前置活动完成后才能结束此活动")
			}
			updated, submitted, err := applyTemplateSimulationForm(record.Values, fields, input.Values, flow.Forms[node.FormID])
			if err != nil {
				return err
			}
			if !templateSimulationDeliverablesComplete(node.PlanDeliverables, deliverables.nodesCompleted[node.ID], deliverables.creationValues) {
				return planDeliverableIncomplete()
			}
			if node.RequireActualWorkTime && !step.WorkTimeRegistered {
				return recordNodeWorkTimeRequired()
			}
			values, branchValues = updated, submitted
		}
		attempt.confirm(step.ActorID, alreadyConfirmed, complete, input, conclusion, graph.outgoing[node.ID], branchValues, now)
		if complete {
			graph.advanceWithStartGate(next, current, now, presetNodeStartBlocks(*flow.NodeFlow, *next, current))
		}
	}
	status := next.status(flow, current)
	if deliverables.taskBlocked && statusCategory(record.Workflow, record.Status) != "done" && statusCategory(record.Workflow, status) == "done" {
		return planDeliverableIncomplete()
	}
	*state = *next
	record.Status, record.Values = status, values
	record.Revision++
	return nil
}

func advanceTemplateSimulationDeliverableNodes(record *Record, flow recordFlowSnapshot, state *recordNodeState, deliverables templateSimulationDeliverables) {
	if len(deliverables.nodesCompleted) == 0 {
		return
	}
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	nodes := indexBy(flow.NodeFlow.Nodes, func(node SpaceWorkflowNode) string { return node.ID })
	current := state.currentAttempts()
	for {
		progress := false
		for node, index := range graph.deliverableCompletionCandidates(nodes, *state, current) {
			if !templateSimulationDeliverablesComplete(node.PlanDeliverables, deliverables.nodesCompleted[node.ID], deliverables.creationValues) ||
				!templateSimulationNodeFinishReady(*flow.NodeFlow, *state, current, node.ID) {
				continue
			}
			next, nextCurrent := state, current
			if deliverables.taskBlocked {
				next = &recordNodeState{Attempts: slices.Clone(state.Attempts)}
				nextCurrent = maps.Clone(current)
			}
			now := nodeActionTime()
			next.Attempts[index].finish(graph.outgoing[node.ID], record.Values, now)
			graph.advanceWithStartGate(next, nextCurrent, now, presetNodeStartBlocks(*flow.NodeFlow, *next, nextCurrent))
			status := next.status(flow, nextCurrent)
			if deliverables.taskBlocked && statusCategory(record.Workflow, record.Status) != "done" && statusCategory(record.Workflow, status) == "done" {
				continue
			}
			*state, current, record.Status = *next, nextCurrent, status
			record.Revision++
			progress = true
			break
		}
		if !progress {
			return
		}
	}
}

func templateSimulationNodeFinishReady(flow SpaceNodeFlow, state recordNodeState, current map[string]int, nodeID string) bool {
	return !slices.ContainsFunc(flow.ActivityDependencies, func(edge SpaceNodeActivityDependency) bool {
		return edge.TargetNodeID == nodeID && edge.Kind == taskDependencyFinishToFinish && !presetNodeCompleted(state, current, edge.PredecessorNodeID)
	})
}
