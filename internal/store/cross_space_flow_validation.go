package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

type crossSpaceFlowCatalog struct {
	revision                    int64
	workflows                   []CrossSpaceFlowWorkflow
	targetWorkflows             []CrossSpaceFlowWorkflow
	prerequisiteTargetWorkflows []CrossSpaceFlowWorkflow
}

func loadCrossSpaceFlowCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossSpaceFlowCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossSpaceFlowCatalog{}, nil
	}
	if err != nil {
		return crossSpaceFlowCatalog{}, err
	}
	return projectCrossSpaceFlowCatalog(revision, definition, kind, endpoint), nil
}

func projectCrossSpaceFlowCatalog(revision int64, definition ProjectDefinition, kind ProjectWorkItemType, endpoint CrossSpaceRelationEndpoint) crossSpaceFlowCatalog {
	if kind.ID == "" || kind.ID != endpoint.TypeID || kind.Disabled {
		return crossSpaceFlowCatalog{}
	}
	catalog := crossSpaceFlowCatalog{revision: revision}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, id := range kind.WorkflowIDs {
		workflow, exists := workflows[id]
		if !exists || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, id)) {
			continue
		}
		if source := projectCrossSpaceFlowWorkflow(workflow, false); len(source.Transitions)+len(source.Nodes) > 0 {
			catalog.workflows = append(catalog.workflows, source)
		}
		if target := projectCrossSpaceFlowWorkflow(workflow, true); len(target.Transitions)+len(target.Nodes) > 0 {
			catalog.targetWorkflows = append(catalog.targetWorkflows, target)
		}
		if target := projectCrossSpaceFlowPrerequisiteTarget(workflow); len(target.Transitions)+len(target.Nodes) > 0 {
			catalog.prerequisiteTargetWorkflows = append(catalog.prerequisiteTargetWorkflows, target)
		}
	}
	return catalog
}

func projectCrossSpaceFlowWorkflow(workflow ProjectWorkflow, target bool) CrossSpaceFlowWorkflow {
	result := CrossSpaceFlowWorkflow{ID: workflow.ID, Name: workflow.Name}
	if workflow.NodeFlow != nil {
		for _, node := range workflow.NodeFlow.Nodes {
			if crossSpaceFlowAutomaticNode(node) || (!target && !node.Restricted &&
				(node.Completion != automaticNodeCompletion || validProjectAutomaticNode(node))) {
				result.Nodes = append(result.Nodes, CrossSpaceFlowItem{ID: node.ID, Name: node.Name, Automatic: node.Completion == automaticNodeCompletion})
			}
		}
		return result
	}
	statusIDs := make(map[string]bool, len(workflow.Statuses))
	for _, transition := range workflow.Transitions {
		if transition.From == transition.To || (target && (len(transition.RoleIDs) > 0 || transition.FormID != "")) {
			continue
		}
		result.Transitions = append(result.Transitions, CrossSpaceFlowTransition{From: transition.From, To: transition.To})
		statusIDs[transition.From], statusIDs[transition.To] = true, true
	}
	for _, status := range workflow.Statuses {
		if statusIDs[status.ID] {
			result.Statuses = append(result.Statuses, CrossSpaceFlowItem{ID: status.ID, Name: status.Name})
		}
	}
	return result
}

func projectCrossSpaceFlowPrerequisiteTarget(workflow ProjectWorkflow) CrossSpaceFlowWorkflow {
	if workflow.NodeFlow == nil {
		return projectCrossSpaceFlowWorkflow(workflow, false)
	}
	result := CrossSpaceFlowWorkflow{ID: workflow.ID, Name: workflow.Name}
	for _, node := range workflow.NodeFlow.Nodes {
		result.Nodes = append(result.Nodes, CrossSpaceFlowItem{ID: node.ID, Name: node.Name, Automatic: validProjectAutomaticNode(node)})
	}
	return result
}

func (catalog crossSpaceFlowCatalog) value() crossspacekit.FlowCatalog {
	return crossspacekit.FlowCatalog{Revision: catalog.revision, Workflows: catalog.workflows,
		TargetWorkflows: catalog.targetWorkflows, PrerequisiteTargetWorkflows: catalog.prerequisiteTargetWorkflows}
}

func crossSpaceFlowRuleSourceAllowed(rule CrossSpaceFlowRule, workflows []CrossSpaceFlowWorkflow) bool {
	return crossspacekit.CrossSpaceFlowRuleSourceAllowed(rule, workflows)
}

func crossSpaceFlowTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
	return crossspacekit.CrossSpaceFlowTargetAllowed(target, workflows)
}

func crossSpaceFlowPrerequisiteTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
	return crossspacekit.CrossSpaceFlowPrerequisiteTargetAllowed(target, workflows)
}

func crossSpaceFlowRuleValid(rule CrossSpaceFlowRule, grant CrossSpaceFlowGrant, sourceCatalog, targetCatalog crossSpaceFlowCatalog) bool {
	return crossspacekit.CrossSpaceFlowRuleValid(rule, grant, sourceCatalog.value(), targetCatalog.value())
}
