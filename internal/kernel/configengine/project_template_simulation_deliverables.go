package configengine

import (
	"encoding/json"
	"slices"
)

type templateSimulationDeliverables struct {
	// taskBlock is the error that keeps the sample from reaching a done status, if any.
	taskBlock      error
	nodesCompleted map[string][]string
	nodeOutcomes   map[string]map[string]string
	trimmed        map[string][]string
	// creationValues decide which conditional deliverables the sample would have generated.
	creationValues map[string]json.RawMessage
}

func invalidTemplateSimulationDeliverables() error {
	return invalid("invalid_template_simulation_deliverables", "请选择当前任务或流程节点已配置的不同交付物，最多选择 40 个")
}

func validateTemplateSimulationDeliverableInput(input TemplateSimulationInput) error {
	if len(input.CompletedNodeDeliverableIDs) > maxProjectNodeFlowNodes ||
		len(input.TrimmedNodeElementKeys) > maxProjectNodeFlowNodes ||
		len(input.NodeDeliverableOutcomes) > maxProjectNodeFlowNodes ||
		!validDefinitionIDs(input.CompletedTaskDeliverableIDs, maxPlanDeliverableSlots) ||
		!validTemplateSimulationDeliverableOutcomes(input.TaskDeliverableOutcomes, input.CompletedTaskDeliverableIDs) {
		return invalidTemplateSimulationDeliverables()
	}
	outcomeCount := 0
	for id, outcomes := range input.NodeDeliverableOutcomes {
		if !configIdentifier.MatchString(id) || outcomes == nil {
			return invalidTemplateSimulationDeliverables()
		}
		for bindingID, outcome := range outcomes {
			if !configIdentifier.MatchString(bindingID) || !ValidNodeConclusionOutcome(outcome) {
				return invalidTemplateSimulationDeliverables()
			}
		}
		outcomeCount += len(outcomes)
	}
	if outcomeCount > maxPlanDeliverableSlots {
		return invalidTemplateSimulationDeliverables()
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
	trimmedCount := 0
	for id, keys := range input.TrimmedNodeElementKeys {
		if !configIdentifier.MatchString(id) || keys == nil || !validDefinitionIDs(keys, maxPlanDeliverableSlots) {
			return invalidTemplateSimulationDeliverables()
		}
		trimmedCount += len(keys)
	}
	if trimmedCount > maxPlanDeliverableSlots {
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
	if len(input.CompletedNodeDeliverableIDs)+len(input.TrimmedNodeElementKeys)+len(input.NodeDeliverableOutcomes) > 0 {
		if flow == nil {
			return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
		}
		nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
		count := len(input.CompletedTaskDeliverableIDs)
		for id, completed := range input.CompletedNodeDeliverableIDs {
			node, exists := nodes[id]
			if !exists || !validTemplateSimulationDeliverableBindings(node.PlanDeliverables, completed) {
				return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
			}
			count += len(completed)
		}
		for id, outcomes := range input.NodeDeliverableOutcomes {
			node, exists := nodes[id]
			if !exists {
				return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
			}
			added, err := validateTemplateSimulationNodeOutcomes(node, input.CompletedNodeDeliverableIDs[id], outcomes, creationValues)
			if err != nil {
				return templateSimulationDeliverables{}, err
			}
			count += added
		}
		for id, keys := range input.TrimmedNodeElementKeys {
			node, exists := nodes[id]
			if !exists {
				return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
			}
			added, err := validateTemplateSimulationTrimmedElements(node.PlanDeliverables, keys, input.CompletedNodeDeliverableIDs[id],
				input.NodeDeliverableOutcomes[id], creationValues)
			if err != nil {
				return templateSimulationDeliverables{}, err
			}
			count += added
		}
		if count > maxPlanDeliverableSlots {
			return templateSimulationDeliverables{}, invalidTemplateSimulationDeliverables()
		}
	}
	return templateSimulationDeliverables{
		taskBlock:      templateSimulationDeliverablesBlock(task, input.CompletedTaskDeliverableIDs, input.TaskDeliverableOutcomes, nil, creationValues),
		nodesCompleted: input.CompletedNodeDeliverableIDs, nodeOutcomes: input.NodeDeliverableOutcomes,
		trimmed: input.TrimmedNodeElementKeys, creationValues: creationValues}, nil
}

// An active bound conclusion can inform an element rule without finishing the
// child. Other sample outcomes continue to describe completed deliverables.
func validateTemplateSimulationNodeOutcomes(node ProjectWorkflowNode, completed []string, outcomes map[string]string,
	creationValues map[string]json.RawMessage) (int, error) {
	if !node.Conclusion.HasElementRules() || len(outcomes) == 0 {
		if !validTemplateSimulationDeliverableOutcomes(outcomes, completed) {
			return 0, invalidTemplateSimulationDeliverables()
		}
		return 0, nil
	}
	if node.PlanDeliverables == nil {
		return 0, invalidTemplateSimulationDeliverables()
	}
	entries := indexBy(node.PlanDeliverables.Generate, func(entry ProjectPlanDeliverableGeneration) string { return entry.ID })
	unfinished := 0
	for id, outcome := range outcomes {
		entry := entries[id]
		if entry.ConclusionNodeID == "" || !PlanDeliverableGenerationAppliesTo(entry, creationValues) || !ValidNodeConclusionOutcome(outcome) {
			return 0, invalidTemplateSimulationDeliverables()
		}
		if !slices.Contains(completed, id) {
			unfinished++
		}
	}
	return unfinished, nil
}

func validateTemplateSimulationTrimmedElements(plan *ProjectPlanDeliverables, keys, completed []string, outcomes map[string]string,
	creationValues map[string]json.RawMessage) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	if plan == nil {
		return 0, invalidTemplateSimulationDeliverables()
	}
	entries := indexBy(plan.Generate, func(entry ProjectPlanDeliverableGeneration) string { return entry.ElementKey })
	unique := 0
	for _, key := range keys {
		entry, exists := entries[key]
		if !exists || key == "" {
			return 0, invalidTemplateSimulationDeliverables()
		}
		if !entry.Trimmable {
			return 0, invalid("invalid_template_simulation_review_element_trim", "所选评审要素未开启裁剪")
		}
		if !PlanDeliverableGenerationAppliesTo(entry, creationValues) {
			return 0, invalid("invalid_template_simulation_review_element_trim", "样例创建值未满足所选评审要素的生成条件")
		}
		if _, hasConclusion := outcomes[entry.ID]; hasConclusion {
			return 0, invalid("invalid_template_simulation_review_element_trim", "已有样例结论的评审要素不能裁剪")
		}
		if !slices.Contains(completed, entry.ID) {
			unique++
		}
	}
	return unique, nil
}

// validTemplateSimulationDeliverableOutcomes accepts outcomes only for deliverables marked
// completed, since an unfinished deliverable has no conclusion to gate on.
func validTemplateSimulationDeliverableOutcomes(outcomes map[string]string, completed []string) bool {
	for id, outcome := range outcomes {
		if !slices.Contains(completed, id) || !ValidNodeConclusionOutcome(outcome) {
			return false
		}
	}
	return true
}

func (deliverables templateSimulationDeliverables) nodeConclusionEvidence(node ProjectWorkflowNode) recordNodeConclusionEvidence {
	var evidence recordNodeConclusionEvidence
	if !node.Conclusion.HasElementRules() || node.PlanDeliverables == nil {
		return evidence
	}
	for _, entry := range node.PlanDeliverables.Generate {
		if entry.ConclusionNodeID == "" || slices.Contains(deliverables.trimmed[node.ID], entry.ElementKey) || !PlanDeliverableGenerationAppliesTo(entry, deliverables.creationValues) {
			continue
		}
		evidence.AddElementOutcome(deliverables.nodeOutcomes[node.ID][entry.ID], entry.RequireCompletion)
	}
	return evidence
}

func (deliverables templateSimulationDeliverables) nodeBlock(node ProjectWorkflowNode) error {
	return templateSimulationDeliverablesBlock(node.PlanDeliverables, deliverables.nodesCompleted[node.ID],
		deliverables.nodeOutcomes[node.ID], deliverables.trimmed[node.ID], deliverables.creationValues)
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
func templateSimulationDeliverablesBlock(plan *ProjectPlanDeliverables, completed []string, outcomes map[string]string, trimmed []string,
	creationValues map[string]json.RawMessage) error {
	if plan == nil {
		return nil
	}
	concluded := true
	for _, binding := range plan.Generate {
		if !binding.RequireCompletion || slices.Contains(trimmed, binding.ElementKey) || !PlanDeliverableGenerationAppliesTo(binding, creationValues) {
			continue
		}
		if !slices.Contains(completed, binding.ID) {
			return planDeliverableIncomplete()
		}
		if outcome, reached := outcomes[binding.ID]; binding.RequireConclusion != "" &&
			(!reached || !PlanDeliverableConclusionAccepts(binding.RequireConclusion, outcome)) {
			concluded = false
		}
	}
	if !concluded {
		return planDeliverableConclusionUnmet()
	}
	return nil
}
