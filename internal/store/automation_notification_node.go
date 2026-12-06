package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
)

type automationNotificationNodeOrigin struct {
	trigger    AutomationTrigger
	eventID    string
	nodeID     string
	workflowID string
	attempt    int
}

func validateAutomationNotificationNodeTrigger(trigger AutomationTrigger) error {
	if trigger.EventType != "work_item.node_completed" && trigger.EventType != "work_item.node_activated" &&
		!isAutomationNodeDeadline(trigger) && !isAutomationNodeDwell(trigger) {
		return invalidAutomationDefinition("通知触发节点负责人须使用节点计划日期、节点停留、节点开始或节点完成触发器")
	}
	if !configIdentifier.MatchString(trigger.WorkflowID) ||
		(trigger.NodeID != "" && !configIdentifier.MatchString(trigger.NodeID)) ||
		(trigger.EventType != "work_item.node_activated" && trigger.NodeID == "" && len(trigger.NodeIDs) == 0) {
		return invalidAutomationDefinition("通知节点负责人须明确选择工作流和节点")
	}
	return nil
}

func validateAutomationNotificationNodeWorkflow(definition *ProjectDefinition, trigger AutomationTrigger) error {
	// The common trigger validator already verified the type's workflow and
	// node bindings. Separately require every selected node to be notifyable.
	if definition == nil {
		return invalidAutomationNotificationNode()
	}
	index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == trigger.WorkflowID })
	if index < 0 || definition.Workflows[index].NodeFlow == nil {
		return invalidAutomationNotificationNode()
	}
	flow := definition.Workflows[index].NodeFlow
	selected := trigger.NodeIDs
	if trigger.NodeID != "" {
		selected = []string{trigger.NodeID}
	}
	for _, id := range selected {
		if _, ok := automationNotificationNode(flow, id); !ok {
			return invalidAutomationNotificationNode()
		}
	}
	if len(selected) == 0 && !slices.ContainsFunc(flow.Nodes, func(node ProjectWorkflowNode) bool {
		return notificationNodeSupported(node)
	}) {
		return invalidAutomationNotificationNode()
	}
	return nil
}

func invalidAutomationNotificationNode() error {
	return invalidAutomationDefinition("通知节点负责人仅支持当前工作流中未受限的人工节点")
}

func automationNotificationNode(flow *ProjectNodeFlow, nodeID string) (ProjectWorkflowNode, bool) {
	index := slices.IndexFunc(flow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if index < 0 {
		return ProjectWorkflowNode{}, false
	}
	node := flow.Nodes[index]
	return node, notificationNodeSupported(node)
}

func notificationNodeSupported(node ProjectWorkflowNode) bool {
	return !node.Restricted && (node.Completion == "any" || node.Completion == "all")
}

func automationNotificationNodeCandidates(ctx context.Context, access recordAccess, source Record, action AutomationAction,
	origin automationNotificationNodeOrigin,
) (map[string][]string, error) {
	triggerNode := action.IncludesRecipient(automationNotificationTriggerNodeAssignees)
	activeNodes := action.IncludesRecipient(automationNotificationActiveNodeAssignees)
	if !triggerNode && !activeNodes {
		return nil, nil
	}
	tenantID, projectID := access.actor.TenantID, access.projectID
	flow, err := recordNodeFlow(ctx, access.tx, tenantID, projectID, source.ID)
	if err != nil {
		return nil, err
	}
	if flow == nil || flow.NodeFlow == nil {
		if triggerNode {
			return nil, automationNotificationNodeMismatch()
		}
		return nil, nil
	}
	var triggerOwnerNode ProjectWorkflowNode
	if triggerNode {
		triggerOwnerNode, err = notificationTriggerOwnerNode(ctx, access, source, flow.NodeFlow, origin)
		if err != nil {
			return nil, err
		}
	}
	assignments, err := loadRecordNodeAssigneeSets(ctx, access.tx, tenantID, projectID, source.ID)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, 2)
	if triggerNode {
		out[automationNotificationTriggerNodeAssignees] = automationNotificationNodeOwners(source, triggerOwnerNode, assignments)
	}
	if activeNodes {
		state, err := loadActiveRecordNodeAttempts(ctx, access.tx, tenantID, projectID, source.ID)
		if err != nil {
			return nil, err
		}
		nodes := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
		for _, attempt := range state.Attempts {
			node := nodes[attempt.NodeID]
			out[automationNotificationActiveNodeAssignees] = append(out[automationNotificationActiveNodeAssignees],
				automationNotificationNodeOwners(source, node, assignments)...)
		}
	}
	return out, nil
}

func notificationTriggerOwnerNode(ctx context.Context, access recordAccess, source Record, flow *ProjectNodeFlow,
	origin automationNotificationNodeOrigin,
) (ProjectWorkflowNode, error) {
	if origin.workflowID == "" || origin.workflowID != source.WorkflowID || origin.workflowID != origin.trigger.WorkflowID ||
		origin.attempt < 1 || origin.attempt > math.MaxInt32 || !origin.selectsNode() {
		return ProjectWorkflowNode{}, automationNotificationNodeMismatch()
	}
	node, supported := automationNotificationNode(flow, origin.nodeID)
	if !supported || (origin.trigger.EventType != "work_item.node_completed" && source.Status == flow.CompletedStatusID) {
		return ProjectWorkflowNode{}, automationNotificationNodeMismatch()
	}
	return node, requireAutomationNotificationNodeAttempt(ctx, access, source.ID, origin)
}

func automationNotificationNodeOwners(source Record, node ProjectWorkflowNode, assignments map[string][]string) []string {
	if node.Completion != "any" && node.Completion != "all" {
		return nil
	}
	explicit := assignments[node.ID]
	switch effectiveNodeAssigneeMode(node) {
	case NodeAssigneeModeRoleLinked:
		var out []string
		for _, role := range node.RoleIDs {
			if !slices.Contains(source.inactiveRoleIDs, role) {
				out = append(out, source.RoleAssignments[role]...)
			}
		}
		return out
	case NodeAssigneeModeRoleScope:
		var out []string
		for _, member := range explicit {
			if containsNodeRole(node.RoleIDs, source.RoleAssignments, member) {
				out = append(out, member)
			}
		}
		return out
	default:
		return explicit
	}
}

func (origin automationNotificationNodeOrigin) selectsNode() bool {
	if origin.nodeID == "" {
		return false
	}
	if origin.trigger.NodeID != "" {
		return origin.nodeID == origin.trigger.NodeID
	}
	return (origin.trigger.EventType == "work_item.node_activated" && len(origin.trigger.NodeIDs) == 0) ||
		slices.Contains(origin.trigger.NodeIDs, origin.nodeID)
}

func requireAutomationNotificationNodeAttempt(ctx context.Context, access recordAccess, recordID string,
	origin automationNotificationNodeOrigin,
) error {
	var current, latest int
	var state string
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_attempt.attempt,0), COALESCE(current_attempt.snapshot->>'state',''),
		COALESCE((SELECT prior.attempt FROM record_node_attempts prior
			WHERE (prior.tenant_id,prior.project_id,prior.record_id,prior.node_id)=($1,$2,$3,$4)
			ORDER BY prior.attempt DESC LIMIT 1),0)
		FROM records item LEFT JOIN record_node_attempts current_attempt ON
			(current_attempt.tenant_id,current_attempt.project_id,current_attempt.record_id,current_attempt.current_node_id)=
			(item.tenant_id,item.project_id,item.id,$4)
		WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3)`,
		access.actor.TenantID, access.projectID, recordID, origin.nodeID).Scan(&current, &state, &latest)
	if errors.Is(err, sql.ErrNoRows) {
		return automationNotificationNodeMismatch()
	}
	if err != nil {
		return err
	}
	if !origin.matchesAttempt(current, latest, state) {
		return automationNotificationNodeMismatch()
	}
	return nil
}

func (origin automationNotificationNodeOrigin) matchesAttempt(current, latest int, state string) bool {
	switch {
	case isAutomationNodeDeadline(origin.trigger):
		// Match the scheduler's future attempt number for unopened nodes.
		if current == 0 {
			return latest < math.MaxInt32 && origin.attempt == latest+1
		}
		return origin.attempt == current && (state == nodeInactive || state == nodeWaiting || state == nodeActive)
	case isAutomationNodeDwell(origin.trigger) || origin.trigger.EventType == "work_item.node_activated":
		return origin.attempt == current && state == nodeActive
	case origin.trigger.EventType == "work_item.node_completed":
		return origin.attempt == current && state == nodeCompleted
	default:
		return false
	}
}

func automationNotificationNodeMismatch() error {
	return conflict(automationNotificationSourceNodeMismatchCode, "触发节点的流程或轮次已变更，无法发送通知")
}
