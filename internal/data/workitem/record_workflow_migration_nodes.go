package workitem

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	migratedNodeCarried   = "carried"
	migratedNodeComplete  = "confirmed_by_migration"
	migratedNodeRestarted = "restarted"
)

type recordWorkflowMigrationNodes struct {
	source   map[string]configmodel.ProjectWorkflowNode
	target   map[string]configmodel.ProjectWorkflowNode
	toTarget map[string]string
	toSource map[string]string
}

func planRecordWorkflowMigrationNodes(previous *recordFlowSnapshot, state recordNodeState, target recordFlowSnapshot,
	values map[string]json.RawMessage, mappings []RecordWorkflowMigrationNodeMapping, completeNodeIDs []string,
	now time.Time,
) (recordNodeState, []RecordWorkflowMigrationNodeChange, error) {
	var previousNodes, targetNodes []configmodel.ProjectWorkflowNode
	if previous != nil && previous.NodeFlow != nil {
		previousNodes = previous.NodeFlow.Nodes
	}
	if target.NodeFlow != nil {
		targetNodes = target.NodeFlow.Nodes
	}
	nodes, err := resolveRecordWorkflowMigrationNodes(previousNodes, targetNodes, mappings)
	if err != nil {
		return recordNodeState{}, nil, err
	}
	confirm := make(map[string]bool, len(completeNodeIDs))
	for _, id := range completeNodeIDs {
		if nodes.target[id].Completion == automaticNodeCompletion {
			return recordNodeState{}, nil, invalid("node_automatic_completion_required", "自动完成节点须由联动规则处理，迁移不可显式确认")
		}
		if hasRequiredMigrationNodeDeliverables(nodes.target[id]) {
			return recordNodeState{}, nil, conflict("workflow_migration_deliverables_required", "请在升级后完成规定的交付物，再确认此节点")
		}
		if nodes.target[id].RequireActualWorkTime {
			return recordNodeState{}, nil, workitemmodel.RecordNodeWorkTimeRequired()
		}
		if nodes.target[id].ID == "" || nodes.toSource[id] != "" || confirm[id] {
			return recordNodeState{}, nil, invalid("invalid_workflow_migration_node_completion", "只能显式完成不同的新增节点，映射节点应使用已有处理进度")
		}
		confirm[id] = true
	}

	// Archive the active generation without altering its votes, completion times
	// or branch choices. Number newly allocated attempts after this same ledger.
	next := recordNodeState{Attempts: slices.Clone(state.Attempts)}
	sourceAttempts := state.CurrentAttempts()
	for id, index := range sourceAttempts {
		if nodes.source[id].ID == "" {
			return recordNodeState{}, nil, conflict("workflow_migration_invalid_node_state", "现有节点轮次与来源流程不一致")
		}
		next.Attempts[index].InvalidatedAt = &now
		next.Attempts[index].ArchivedByWorkflowMigration = true
	}
	if previous != nil && previous.NodeFlow != nil {
		if _, exists := sourceAttempts[previous.NodeFlow.StartNodeID]; !exists {
			return recordNodeState{}, nil, conflict("workflow_migration_invalid_node_state", "来源流程缺少起始节点的当前轮次")
		}
	}

	current := make(map[string]int, len(targetNodes))
	var waiting map[string]bool
	if target.NodeFlow != nil {
		if err := nodes.rebuild(previous, target, values, confirm, state, sourceAttempts, &next, current, now); err != nil {
			return recordNodeState{}, nil, err
		}
		waiting = deferNewMigratedNodeStarts(*target.NodeFlow, &next, current)
		if err := validateMigratedNodePresets(*target.NodeFlow, nodes.target, next, current); err != nil {
			return recordNodeState{}, nil, err
		}
	}
	return next, nodes.changes(previousNodes, targetNodes,
		state, next, sourceAttempts, current, waiting), nil
}

func deferNewMigratedNodeStarts(flow configmodel.ProjectNodeFlow, state *recordNodeState, current map[string]int) map[string]bool {
	waiting := workitemmodel.PresetNodeStartBlocks(flow, *state, current)
	for id := range waiting {
		index, exists := current[id]
		if !exists || state.Attempts[index].State != nodeActive || state.Attempts[index].MigratedFrom != nil {
			delete(waiting, id)
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	// New active proposals have not contributed completions to the native graph.
	// Leave their attempts unallocated until the new workflow gate opens.
	state.Attempts = slices.DeleteFunc(state.Attempts, func(attempt configmodel.RecordNodeAttempt) bool {
		return attempt.InvalidatedAt == nil && waiting[attempt.NodeID]
	})
	clear(current)
	for id, index := range state.CurrentAttempts() {
		current[id] = index
	}
	return waiting
}

func validateMigratedNodePresets(flow configmodel.ProjectNodeFlow, nodes map[string]configmodel.ProjectWorkflowNode, state recordNodeState, current map[string]int) error {
	for _, edge := range flow.ActivityDependencies {
		index, present := current[edge.TargetNodeID]
		if !present {
			continue
		}
		phase := state.Attempts[index].State
		if (phase == nodeCompleted || (phase == nodeActive && edge.Kind == taskDependencyFinishToStart)) &&
			!workitemmodel.PresetNodeCompleted(state, current, edge.PredecessorNodeID) {
			return conflict("workflow_migration_plan_dependency_incomplete", "节点「"+nodes[edge.TargetNodeID].Name+"」的进度不满足目标流程的依赖条件")
		}
	}
	return nil
}

func resolveRecordWorkflowMigrationNodes(previous, target []configmodel.ProjectWorkflowNode, mappings []RecordWorkflowMigrationNodeMapping) (recordWorkflowMigrationNodes, error) {
	nodes := recordWorkflowMigrationNodes{
		source:   indexBy(previous, func(node configmodel.ProjectWorkflowNode) string { return node.ID }),
		target:   indexBy(target, func(node configmodel.ProjectWorkflowNode) string { return node.ID }),
		toTarget: make(map[string]string),
		toSource: make(map[string]string),
	}
	for _, mapping := range mappings {
		source, target := mapping.SourceNodeID, mapping.TargetNodeID
		if nodes.source[source].ID == "" || nodes.target[target].ID == "" || nodes.toTarget[source] != "" || nodes.toSource[target] != "" {
			return recordWorkflowMigrationNodes{}, invalid("invalid_workflow_migration_node_mapping", "来源与目标节点必须存在，映射须一一对应")
		}
		nodes.toTarget[source], nodes.toSource[target] = target, source
	}
	for _, node := range previous {
		id := node.ID
		if nodes.target[id].ID != "" && nodes.toTarget[id] == "" && nodes.toSource[id] == "" {
			nodes.toTarget[id], nodes.toSource[id] = id, id
		}
	}
	return nodes, nil
}

func (nodes recordWorkflowMigrationNodes) rebuild(previous *recordFlowSnapshot, target recordFlowSnapshot,
	values map[string]json.RawMessage, confirm map[string]bool, state recordNodeState, sourceAttempts map[string]int,
	next *recordNodeState, current map[string]int, now time.Time,
) error {
	graph := compileRecordNodeGraph(*target.NodeFlow)
	if len(graph.Ordered) != len(nodes.target) || nodes.target[target.NodeFlow.StartNodeID].ID == "" {
		return invalid("workflow_migration_invalid_target_graph", "目标流程的节点无法从起点完整遍历")
	}
	var previousGraph recordNodeGraph
	if previous != nil && previous.NodeFlow != nil {
		previousGraph = compileRecordNodeGraph(*previous.NodeFlow)
	}
	for _, id := range graph.Ordered {
		status := recordWorkflowMigratedNodeState(id, target.NodeFlow.StartNodeID, graph, *next, current)
		sourceID := nodes.toSource[id]
		sourceIndex, hasOrigin := sourceAttempts[sourceID]
		if confirm[id] && status != nodeActive {
			return conflict("workflow_migration_node_completion_unreachable", "新增节点「"+nodes.target[id].Name+"」尚未到达或前置节点未完成")
		}
		if status == nodeInactive {
			continue
		}
		index := next.OpenAttempt(id, status, now)
		current[id] = index
		attempt := &next.Attempts[index]
		var origin configmodel.RecordNodeAttempt
		if hasOrigin {
			origin = state.Attempts[sourceIndex]
			attempt.MigratedFrom = &configmodel.RecordNodeMigrationOrigin{NodeID: origin.NodeID, Attempt: origin.Attempt}
		}
		if status != nodeActive {
			continue
		}
		switch {
		case confirm[id]:
			if err := validateRecordWorkflowMigrationCompletion(target, nodes.target[id], values); err != nil {
				return err
			}
			attempt.MigrationDisposition = migratedNodeComplete
		case hasOrigin && origin.State == nodeCompleted &&
			compatibleRecordWorkflowMigrationApproval(*previous, target, nodes.source[sourceID], nodes.target[id], origin):
			attempt.MigrationDisposition = migratedNodeCarried
		default:
			if hasOrigin {
				attempt.MigrationDisposition = migratedNodeRestarted
			}
			continue
		}
		attempt.State, attempt.ClosedAt = nodeCompleted, &now
		if attempt.MigrationDisposition == migratedNodeCarried && origin.Conclusion != nil {
			// The carried approval keeps its overall conclusion; both nodes define the same options.
			carried := *origin.Conclusion
			attempt.Conclusion = &carried
		}
		attempt.SelectedSuccessorIDs = workitemmodel.SelectRecordNodeSuccessors(graph.Outgoing[id], values, attempt.Conclusion)
		if attempt.MigrationDisposition == migratedNodeCarried {
			if selected, ok := carryRecordWorkflowMigrationBranch(origin, previousGraph.Outgoing[sourceID], graph.Outgoing[id], nodes.toTarget); ok {
				attempt.SelectedSuccessorIDs = selected
			}
		}
	}
	return nil
}

func recordWorkflowMigratedNodeState(id, start string, graph recordNodeGraph, state recordNodeState, current map[string]int) string {
	if id == start {
		return nodeActive
	}
	selected := false
	for _, parent := range graph.Incoming[id] {
		index, exists := current[parent]
		if !exists || state.Attempts[index].State == nodeActive {
			return nodeInactive
		}
		selected = selected || slices.Contains(state.Attempts[index].SelectedSuccessorIDs, id)
	}
	if selected {
		return nodeActive
	}
	return nodeSkipped
}

func compatibleRecordWorkflowMigrationApproval(previous, target recordFlowSnapshot, from, to configmodel.ProjectWorkflowNode, origin configmodel.RecordNodeAttempt) bool {
	if hasRequiredMigrationNodeDeliverables(to) || to.Conclusion.HasElementRules() ||
		(to.RequireActualWorkTime && !from.RequireActualWorkTime) ||
		(to.Restricted && !from.Restricted) ||
		!workitemmodel.SameDefinition(from.Conclusion, to.Conclusion) {
		return false
	}
	if from.Completion == automaticNodeCompletion || to.Completion == automaticNodeCompletion {
		return configengine.CrossSpaceFlowAutomaticNode(from) && configengine.CrossSpaceFlowAutomaticNode(to) &&
			origin.ClosedAt != nil && len(origin.Votes) == 0 && origin.MigrationDisposition != migratedNodeComplete
	}
	// Independently assigned owners belong to a record's workflow pin. A new
	// pin has no such assignments, so its completion must be obtained anew.
	if effectiveNodeAssigneeMode(from) != nodeAssigneeModeRoleLinked || effectiveNodeAssigneeMode(to) != nodeAssigneeModeRoleLinked {
		return false
	}
	if from.Completion != to.Completion || !equalWorkflowMigrationIDs(from.RoleIDs, to.RoleIDs) {
		return false
	}
	beforeRoles := indexBy(previous.Roles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	afterRoles := indexBy(target.Roles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	for _, id := range from.RoleIDs {
		if beforeRoles[id].ID == "" || afterRoles[id].ID == "" || beforeRoles[id].Multiple != afterRoles[id].Multiple {
			return false
		}
	}
	beforeForm, afterForm := previous.Forms[from.FormID], target.Forms[to.FormID]
	if beforeForm == nil || afterForm == nil {
		return from.FormID == "" && to.FormID == ""
	}
	if len(beforeForm.Fields) != len(afterForm.Fields) {
		return false
	}
	fields := indexBy(afterForm.Fields, func(field configmodel.Field) string { return field.ID })
	for _, field := range beforeForm.Fields {
		next := fields[field.ID]
		if next.ID == "" || field.Kind != next.Kind || field.Required != next.Required ||
			!equalWorkflowMigrationIDs(field.ReadRoleIDs, next.ReadRoleIDs) ||
			!equalWorkflowMigrationIDs(field.WriteRoleIDs, next.WriteRoleIDs) ||
			!equalWorkflowMigrationIDs(field.ReadGroupIDs, next.ReadGroupIDs) ||
			!equalWorkflowMigrationIDs(field.WriteGroupIDs, next.WriteGroupIDs) ||
			!equalWorkflowMigrationOptions(field.Options, next.Options) ||
			!equalWorkflowMigrationCompoundChildren(field.Children, next.Children) {
			return false
		}
	}
	return true
}

func hasRequiredMigrationNodeDeliverables(node configmodel.ProjectWorkflowNode) bool {
	return node.PlanDeliverables != nil && slices.ContainsFunc(node.PlanDeliverables.Generate, func(binding configmodel.ProjectPlanDeliverableGeneration) bool {
		return binding.RequireCompletion
	})
}

func equalWorkflowMigrationIDs(first, second []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(first)), slices.Sorted(slices.Values(second)))
}

func equalWorkflowMigrationOptions(first, second []configmodel.Option) bool {
	if len(first) != len(second) {
		return false
	}
	byID := indexBy(second, func(option configmodel.Option) string { return option.ID })
	for _, option := range first {
		if byID[option.ID] != option {
			return false
		}
	}
	return true
}

func equalWorkflowMigrationCompoundChildren(first, second []configmodel.CompoundFieldChild) bool {
	if len(first) != len(second) {
		return false
	}
	byID := indexBy(second, func(child configmodel.CompoundFieldChild) string { return child.ID })
	for _, child := range first {
		other, found := byID[child.ID]
		if !found || child.Kind != other.Kind || child.Required != other.Required ||
			!equalWorkflowMigrationOptions(child.Options, other.Options) {
			return false
		}
	}
	return true
}

func validateRecordWorkflowMigrationCompletion(flow recordFlowSnapshot, node configmodel.ProjectWorkflowNode, values map[string]json.RawMessage) error {
	if node.Conclusion != nil {
		// Migration cannot record the owners' conclusions; the node is confirmed in the new flow.
		return conflict("workflow_migration_node_conclusion_required", "节点「"+node.Name+"」须由负责人填写完成结论，不能在迁移时直接完成")
	}
	if node.Completion == "all" || node.Restricted {
		return conflict("workflow_migration_node_approval_required", "节点「"+node.Name+"」须由负责人审批，不能在迁移时直接完成")
	}
	if node.FormID == "" {
		return nil
	}
	form := flow.Forms[node.FormID]
	if form == nil {
		return invalid("workflow_migration_missing_node_form", "目标流程缺少节点「"+node.Name+"」的表单定义")
	}
	for _, field := range form.Fields {
		if field.Required && (len(values[field.ID]) == 0 || validateRecordFieldValue(field, values[field.ID]) != nil) {
			return conflict("workflow_migration_node_form_incomplete", "新增节点「"+node.Name+"」的必填表单值缺失或不符合目标流程")
		}
	}
	return nil
}

func carryRecordWorkflowMigrationBranch(attempt configmodel.RecordNodeAttempt, previous, target []configmodel.ProjectNodeEdge, toTarget map[string]string) ([]string, bool) {
	if len(previous) != len(target) {
		return nil, false
	}
	targetEdges := indexBy(target, func(edge configmodel.ProjectNodeEdge) string { return edge.To })
	for _, edge := range previous {
		current, ok := targetEdges[toTarget[edge.To]]
		if !ok || current.Otherwise != edge.Otherwise || !workitemmodel.SameDefinition(current.Condition, edge.Condition) ||
			!slices.Equal(current.ConclusionIDs, edge.ConclusionIDs) {
			return nil, false
		}
	}
	selected := make([]string, 0, len(attempt.SelectedSuccessorIDs))
	for _, id := range attempt.SelectedSuccessorIDs {
		mapped := toTarget[id]
		if _, ok := targetEdges[mapped]; !ok {
			return nil, false
		}
		selected = append(selected, mapped)
	}
	return selected, true
}

func (nodes recordWorkflowMigrationNodes) changes(previousNodes, targetNodes []configmodel.ProjectWorkflowNode,
	previous, next recordNodeState, sourceAttempts, current map[string]int, waiting map[string]bool,
) []RecordWorkflowMigrationNodeChange {
	changes := make([]RecordWorkflowMigrationNodeChange, 0, len(previousNodes)+len(targetNodes))
	for _, node := range targetNodes {
		change := RecordWorkflowMigrationNodeChange{TargetNodeID: node.ID, TargetName: node.Name, Action: "added", State: nodeInactive}
		if sourceID := nodes.toSource[node.ID]; sourceID != "" {
			change.SourceNodeID, change.SourceName, change.SourceState = sourceID, nodes.source[sourceID].Name, nodeInactive
			change.Action = "retained"
			if sourceID != node.ID {
				change.Action = "mapped"
			}
			if index, ok := sourceAttempts[sourceID]; ok {
				change.SourceState = previous.Attempts[index].State
			}
		}
		if index, ok := current[node.ID]; ok {
			change.State, change.Disposition = next.Attempts[index].State, next.Attempts[index].MigrationDisposition
		} else if waiting[node.ID] {
			change.State = nodeWaiting
		}
		changes = append(changes, change)
	}
	for _, node := range previousNodes {
		if nodes.toTarget[node.ID] != "" {
			continue
		}
		change := RecordWorkflowMigrationNodeChange{SourceNodeID: node.ID, SourceName: node.Name, SourceState: nodeInactive, Action: "removed"}
		if index, ok := sourceAttempts[node.ID]; ok {
			change.SourceState = previous.Attempts[index].State
		}
		changes = append(changes, change)
	}
	return changes
}
