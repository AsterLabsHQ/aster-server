package configengine

import (
	"slices"

	"ones.local/backend/internal/contracts/crossspacecontract"
)

func ProjectCrossSpaceFlowWorkflow(workflow ProjectWorkflow, target bool) crossspacecontract.CrossSpaceFlowWorkflow {
	result := crossspacecontract.CrossSpaceFlowWorkflow{ID: workflow.ID, Name: workflow.Name}
	if workflow.NodeFlow != nil {
		for _, node := range workflow.NodeFlow.Nodes {
			if CrossSpaceFlowAutomaticNode(node) || (!target && !node.Restricted &&
				(node.Completion != AutomaticNodeCompletion || ValidProjectAutomaticNode(node))) {
				result.Nodes = append(result.Nodes, crossspacecontract.CrossSpaceFlowItem{ID: node.ID, Name: node.Name, Automatic: node.Completion == AutomaticNodeCompletion})
			}
		}
		return result
	}
	statusIDs := make(map[string]bool, len(workflow.Statuses))
	for _, transition := range workflow.Transitions {
		if transition.From == transition.To || (target && (len(transition.RoleIDs) > 0 || transition.FormID != "")) {
			continue
		}
		result.Transitions = append(result.Transitions, crossspacecontract.CrossSpaceFlowTransition{From: transition.From, To: transition.To})
		statusIDs[transition.From], statusIDs[transition.To] = true, true
	}
	for _, status := range workflow.Statuses {
		if statusIDs[status.ID] {
			result.Statuses = append(result.Statuses, crossspacecontract.CrossSpaceFlowItem{ID: status.ID, Name: status.Name})
		}
	}
	return result
}

func ProjectCrossSpaceFlowPrerequisiteTarget(workflow ProjectWorkflow) crossspacecontract.CrossSpaceFlowWorkflow {
	if workflow.NodeFlow == nil {
		return ProjectCrossSpaceFlowWorkflow(workflow, false)
	}
	result := crossspacecontract.CrossSpaceFlowWorkflow{ID: workflow.ID, Name: workflow.Name}
	for _, node := range workflow.NodeFlow.Nodes {
		result.Nodes = append(result.Nodes, crossspacecontract.CrossSpaceFlowItem{ID: node.ID, Name: node.Name, Automatic: ValidProjectAutomaticNode(node)})
	}
	return result
}

func ProjectCrossSpaceFlowCatalog(revision int64, definition ProjectDefinition, kind ProjectWorkItemType, endpoint crossspacecontract.CrossSpaceRelationEndpoint) crossspacecontract.FlowCatalog {
	if kind.ID == "" || kind.ID != endpoint.TypeID || kind.Disabled {
		return crossspacecontract.FlowCatalog{}
	}
	catalog := crossspacecontract.FlowCatalog{Revision: revision}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, id := range kind.WorkflowIDs {
		workflow, exists := workflows[id]
		if !exists || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, id)) {
			continue
		}
		if source := ProjectCrossSpaceFlowWorkflow(workflow, false); len(source.Transitions)+len(source.Nodes) > 0 {
			catalog.Workflows = append(catalog.Workflows, source)
		}
		if target := ProjectCrossSpaceFlowWorkflow(workflow, true); len(target.Transitions)+len(target.Nodes) > 0 {
			catalog.TargetWorkflows = append(catalog.TargetWorkflows, target)
		}
		if target := ProjectCrossSpaceFlowPrerequisiteTarget(workflow); len(target.Transitions)+len(target.Nodes) > 0 {
			catalog.PrerequisiteTargetWorkflows = append(catalog.PrerequisiteTargetWorkflows, target)
		}
	}
	return catalog
}
