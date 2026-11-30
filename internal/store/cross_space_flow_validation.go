package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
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
		result.Transitions = append(result.Transitions, WorkflowTransition{From: transition.From, To: transition.To})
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

func resolveCrossSpaceFlowGrant(ids []string, catalog crossSpaceFlowCatalog) ([]string, []CrossSpaceFlowWorkflow, error) {
	badGrant := invalid("invalid_cross_space_flow_grant", "请选择关系范围内包含可联动状态或节点的流程")
	if len(ids) == 0 || !validDefinitionIDs(ids, 80) {
		return nil, nil, badGrant
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	byID := indexBy(catalog.workflows, func(workflow CrossSpaceFlowWorkflow) string { return workflow.ID })
	workflows := make([]CrossSpaceFlowWorkflow, 0, len(ids))
	for _, id := range ids {
		item, exists := byID[id]
		if !exists {
			return nil, nil, badGrant
		}
		// Stable ordering makes equivalent consent saves independent of editor ordering.
		slices.SortFunc(item.Statuses, func(a, b CrossSpaceFlowItem) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(item.Nodes, func(a, b CrossSpaceFlowItem) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(item.Transitions, func(a, b WorkflowTransition) int {
			if order := cmp.Compare(a.From, b.From); order != 0 {
				return order
			}
			return cmp.Compare(a.To, b.To)
		})
		workflows = append(workflows, item)
	}
	return ids, workflows, nil
}

func crossSpaceFlowGrantCurrent(grant CrossSpaceFlowGrant, catalog crossSpaceFlowCatalog) bool {
	if !grant.Enabled || len(grant.Workflows) == 0 || len(grant.Workflows) != len(grant.WorkflowIDs) {
		return false
	}
	byID := indexBy(catalog.workflows, func(workflow CrossSpaceFlowWorkflow) string { return workflow.ID })
	for _, consented := range grant.Workflows {
		current, exists := byID[consented.ID]
		if !exists || !slices.Contains(grant.WorkflowIDs, consented.ID) ||
			!crossSpaceFlowItemsContain(current.Statuses, consented.Statuses) || !crossSpaceFlowItemsContain(current.Nodes, consented.Nodes) {
			return false
		}
		for _, edge := range consented.Transitions {
			if !slices.Contains(current.Transitions, edge) {
				return false
			}
		}
	}
	return true
}

func crossSpaceFlowItemsContain(current, consented []CrossSpaceFlowItem) bool {
	for _, item := range consented {
		if !slices.ContainsFunc(current, func(candidate CrossSpaceFlowItem) bool {
			return item.ID == candidate.ID && item.Automatic == candidate.Automatic
		}) {
			return false
		}
	}
	return true
}

func normalizeCrossSpaceFlowRules(input, previous []CrossSpaceFlowRule) ([]CrossSpaceFlowRule, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > 80 {
		return nil, invalidCrossSpaceFlowRules()
	}
	type flowGuard struct {
		source     CrossSpaceFlowSource
		workflowID string
		fromStatus string
		toStatus   string
		nodeID     string
		mode       string
	}
	prior := indexBy(previous, func(rule CrossSpaceFlowRule) string { return rule.ID })
	seen := make(map[string]bool, len(input))
	used := make(map[flowGuard]bool, len(input))
	result := make([]CrossSpaceFlowRule, 0, len(input))
	for _, rule := range input {
		rule.Name = strings.TrimSpace(rule.Name)
		guard := flowGuard{source: rule.Source, workflowID: rule.Target.WorkflowID, fromStatus: rule.Target.FromStatusID,
			nodeID: rule.Target.NodeID, mode: rule.Mode}
		if rule.Mode == CrossSpaceFlowPrerequisite {
			guard.toStatus = rule.Target.ToStatusID
		}
		if !configText(rule.Name, 120) || used[guard] || !validCrossSpaceFlowRuleMode(rule.Mode) || !validCrossSpaceFlowSource(rule.Source) ||
			!validCrossSpaceFlowTarget(rule.Target) {
			return nil, invalidCrossSpaceFlowRules()
		}
		if rule.ID == "" {
			id, err := newSystemID()
			if err != nil {
				return nil, err
			}
			rule.ID = id
		} else if _, exists := prior[rule.ID]; !exists || seen[rule.ID] {
			return nil, invalidCrossSpaceFlowRules()
		}
		seen[rule.ID], used[guard] = true, true
		result = append(result, rule)
	}
	slices.SortFunc(result, func(a, b CrossSpaceFlowRule) int { return cmp.Compare(a.ID, b.ID) })
	return result, nil
}

func validCrossSpaceFlowRuleMode(mode string) bool {
	return mode == "" || mode == CrossSpaceFlowPrerequisite
}

func validCrossSpaceFlowTarget(target CrossSpaceFlowTarget) bool {
	if !configIdentifier.MatchString(target.WorkflowID) {
		return false
	}
	if target.NodeID != "" {
		return target.FromStatusID == "" && target.ToStatusID == "" && configIdentifier.MatchString(target.NodeID)
	}
	return validCrossSpaceFlowTransition(target.FromStatusID, target.ToStatusID)
}

func validCrossSpaceFlowTransition(from, to string) bool {
	return from != to && configIdentifier.MatchString(from) && configIdentifier.MatchString(to)
}

func validCrossSpaceFlowSource(source CrossSpaceFlowSource) bool {
	if !configIdentifier.MatchString(source.WorkflowID) {
		return false
	}
	switch source.Kind {
	case CrossSpaceFlowStatusTransition:
		return source.NodeID == "" && validCrossSpaceFlowTransition(source.FromStatusID, source.ToStatusID)
	case CrossSpaceFlowNodeActivated, CrossSpaceFlowNodeCompleted:
		return source.FromStatusID == "" && source.ToStatusID == "" && configIdentifier.MatchString(source.NodeID)
	default:
		return false
	}
}

func invalidCrossSpaceFlowRules() error {
	return invalid("invalid_cross_space_flow_rules", "请选择有效的联动方式、已授权的来源步骤和对应的目标步骤，同一方式的条件不能重复")
}

func crossSpaceFlowRuleSourceAllowed(rule CrossSpaceFlowRule, workflows []CrossSpaceFlowWorkflow) bool {
	source := rule.Source
	if !validCrossSpaceFlowRuleMode(rule.Mode) || !validCrossSpaceFlowSource(source) {
		return false
	}
	for _, workflow := range workflows {
		if workflow.ID != source.WorkflowID {
			continue
		}
		if source.Kind == CrossSpaceFlowStatusTransition {
			return slices.Contains(workflow.Transitions, WorkflowTransition{From: source.FromStatusID, To: source.ToStatusID})
		}
		return slices.ContainsFunc(workflow.Nodes, func(node CrossSpaceFlowItem) bool {
			return node.ID == source.NodeID && (source.Kind == CrossSpaceFlowNodeActivated || !node.Automatic || rule.Mode == CrossSpaceFlowPrerequisite)
		})
	}
	return false
}

func crossSpaceFlowTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
	return matchCrossSpaceFlowTarget(target, workflows, true)
}

func crossSpaceFlowPrerequisiteTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
	return matchCrossSpaceFlowTarget(target, workflows, false)
}

func matchCrossSpaceFlowTarget(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow, requireAutomaticNode bool) bool {
	if !validCrossSpaceFlowTarget(target) {
		return false
	}
	for _, workflow := range workflows {
		if workflow.ID == target.WorkflowID {
			if target.NodeID != "" {
				return slices.ContainsFunc(workflow.Nodes, func(node CrossSpaceFlowItem) bool {
					return node.ID == target.NodeID && (!requireAutomaticNode || node.Automatic)
				})
			}
			return slices.Contains(workflow.Transitions, WorkflowTransition{From: target.FromStatusID, To: target.ToStatusID})
		}
	}
	return false
}

func crossSpaceFlowRuleTargetAllowed(rule CrossSpaceFlowRule, catalog crossSpaceFlowCatalog) bool {
	switch rule.Mode {
	case "":
		return crossSpaceFlowTargetAllowed(rule.Target, catalog.targetWorkflows)
	case CrossSpaceFlowPrerequisite:
		return crossSpaceFlowPrerequisiteTargetAllowed(rule.Target, catalog.prerequisiteTargetWorkflows)
	default:
		return false
	}
}

func crossSpaceFlowRuleValid(rule CrossSpaceFlowRule, grant CrossSpaceFlowGrant, sourceCatalog, targetCatalog crossSpaceFlowCatalog) bool {
	return crossSpaceFlowGrantCurrent(grant, sourceCatalog) &&
		crossSpaceFlowRuleSourceAllowed(rule, grant.Workflows) && crossSpaceFlowRuleTargetAllowed(rule, targetCatalog)
}
