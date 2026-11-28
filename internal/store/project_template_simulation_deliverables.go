package store

import "slices"

type templateSimulationDeliverables struct {
	taskBlocked    bool
	nodesCompleted map[string][]string
}

func invalidTemplateSimulationDeliverables() error {
	return invalid("invalid_template_simulation_deliverables", "请选择当前任务或流程节点已配置的不同交付物，最多选择 40 个")
}

func validateTemplateSimulationDeliverableInput(input TemplateSimulationInput) error {
	if len(input.CompletedNodeDeliverableIDs) > maxSpaceNodeFlowNodes ||
		!validSpaceIDs(input.CompletedTaskDeliverableIDs, maxPlanDeliverableSlots) {
		return invalidTemplateSimulationDeliverables()
	}
	count := len(input.CompletedTaskDeliverableIDs)
	for id, completed := range input.CompletedNodeDeliverableIDs {
		if !configIdentifier.MatchString(id) || completed == nil || !validSpaceIDs(completed, maxPlanDeliverableSlots) {
			return invalidTemplateSimulationDeliverables()
		}
		count += len(completed)
	}
	if count > maxPlanDeliverableSlots {
		return invalidTemplateSimulationDeliverables()
	}
	return nil
}

func loadTemplateSimulationDeliverables(kind SpaceType, flow *SpaceNodeFlow, input TemplateSimulationInput) (templateSimulationDeliverables, error) {
	var task *SpacePlanDeliverables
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
		nodes := indexBy(flow.Nodes, func(node SpaceWorkflowNode) string { return node.ID })
		for id, completed := range input.CompletedNodeDeliverableIDs {
			node, exists := nodes[id]
			if !exists || !validTemplateSimulationDeliverableBindings(node.PlanDeliverables, completed) {
				return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
			}
		}
	}
	return templateSimulationDeliverables{taskBlocked: !templateSimulationDeliverablesComplete(task, input.CompletedTaskDeliverableIDs),
		nodesCompleted: input.CompletedNodeDeliverableIDs}, nil
}

func validTemplateSimulationDeliverableBindings(plan *SpacePlanDeliverables, ids []string) bool {
	for _, id := range ids {
		if plan == nil || !slices.ContainsFunc(plan.Generate, func(binding SpacePlanDeliverableGeneration) bool { return binding.ID == id }) {
			return false
		}
	}
	return true
}

func templateSimulationDeliverablesComplete(plan *SpacePlanDeliverables, completed []string) bool {
	for _, id := range requiredPlanDeliverableIDs(plan) {
		if !slices.Contains(completed, id) {
			return false
		}
	}
	return true
}
