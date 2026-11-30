package store

import (
	"encoding/json"
	"slices"
)

type templateSimulationDeliverables struct {
	// taskBlock is the error that keeps the sample from reaching a done status, if any.
	taskBlock      error
	nodesCompleted map[string][]string
	nodeOutcomes   map[string]map[string]string
	// creationValues decide which conditional deliverables the sample would have generated.
	creationValues map[string]json.RawMessage
}

func invalidTemplateSimulationDeliverables() error {
	return invalid("invalid_template_simulation_deliverables", "请选择当前任务或流程节点已配置的不同交付物，最多选择 40 个")
}

func validateTemplateSimulationDeliverableInput(input TemplateSimulationInput) error {
	if len(input.CompletedNodeDeliverableIDs) > maxProjectNodeFlowNodes ||
		!validDefinitionIDs(input.CompletedTaskDeliverableIDs, maxPlanDeliverableSlots) ||
		!validTemplateSimulationDeliverableOutcomes(input.TaskDeliverableOutcomes, input.CompletedTaskDeliverableIDs) {
		return invalidTemplateSimulationDeliverables()
	}
	for id, outcomes := range input.NodeDeliverableOutcomes {
		if !validTemplateSimulationDeliverableOutcomes(outcomes, input.CompletedNodeDeliverableIDs[id]) {
			return invalidTemplateSimulationDeliverables()
		}
	}
	count := len(input.CompletedTaskDeliverableIDs)
	for id, completed := range input.CompletedNodeDeliverableIDs {
		if !configIdentifier.MatchString(id) || completed == nil || !validDefinitionIDs(completed, maxPlanDeliverableSlots) {
			return invalidTemplateSimulationDeliverables()
		}
		count += len(completed)
	}
	if count > maxPlanDeliverableSlots {
		return invalidTemplateSimulationDeliverables()
	}
	return nil
}

func loadTemplateSimulationDeliverables(kind ProjectWorkItemType, flow *ProjectNodeFlow, input TemplateSimulationInput,
	creationValues map[string]json.RawMessage) (templateSimulationDeliverables, error) {
	var task *ProjectPlanDeliverables
	if kind.IsTask {
		task = kind.PlanDeliverables
	}
	if !validTemplateSimulationDeliverableBindings(task, input.CompletedTaskDeliverableIDs) {
		return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
	}
	if len(input.CompletedNodeDeliverableIDs) != 0 {
		if flow == nil {
			return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
		}
		nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
		for id, completed := range input.CompletedNodeDeliverableIDs {
			node, exists := nodes[id]
			if !exists || !validTemplateSimulationDeliverableBindings(node.PlanDeliverables, completed) {
				return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
			}
		}
	}
	return templateSimulationDeliverables{
		taskBlock:      templateSimulationDeliverablesBlock(task, input.CompletedTaskDeliverableIDs, input.TaskDeliverableOutcomes, creationValues),
		nodesCompleted: input.CompletedNodeDeliverableIDs, nodeOutcomes: input.NodeDeliverableOutcomes, creationValues: creationValues}, nil
}

// validTemplateSimulationDeliverableOutcomes accepts outcomes only for deliverables marked
// completed, since an unfinished deliverable has no conclusion to gate on.
func validTemplateSimulationDeliverableOutcomes(outcomes map[string]string, completed []string) bool {
	for id, outcome := range outcomes {
		if !slices.Contains(completed, id) ||
			(outcome != NodeConclusionPassed && outcome != NodeConclusionNeutral && outcome != NodeConclusionFailed) {
			return false
		}
	}
	return true
}

func (deliverables templateSimulationDeliverables) nodeBlock(node ProjectWorkflowNode) error {
	return templateSimulationDeliverablesBlock(node.PlanDeliverables, deliverables.nodesCompleted[node.ID],
		deliverables.nodeOutcomes[node.ID], deliverables.creationValues)
}

func validTemplateSimulationDeliverableBindings(plan *ProjectPlanDeliverables, ids []string) bool {
	for _, id := range ids {
		if plan == nil || !slices.ContainsFunc(plan.Generate, func(binding ProjectPlanDeliverableGeneration) bool { return binding.ID == id }) {
			return false
		}
	}
	return true
}

// templateSimulationDeliverablesBlock mirrors the runtime gate: an unfinished required deliverable
// blocks first, then a finished one whose conclusion does not meet its requirement.
func templateSimulationDeliverablesBlock(plan *ProjectPlanDeliverables, completed []string, outcomes map[string]string,
	creationValues map[string]json.RawMessage) error {
	if plan == nil {
		return nil
	}
	concluded := true
	for _, binding := range plan.Generate {
		if !binding.RequireCompletion || !binding.appliesTo(creationValues) {
			continue
		}
		if !slices.Contains(completed, binding.ID) {
			return planDeliverableIncomplete()
		}
		if outcome, reached := outcomes[binding.ID]; binding.RequireConclusion != "" &&
			(!reached || !planDeliverableConclusionAccepts(binding.RequireConclusion, outcome)) {
			concluded = false
		}
	}
	if !concluded {
		return planDeliverableConclusionUnmet()
	}
	return nil
}
