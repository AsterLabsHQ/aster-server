package model

import (
	"cmp"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

func ResolveCrossSpaceFlowGrant(ids []string, catalog FlowCatalog) ([]string, []CrossSpaceFlowWorkflow, error) {
	badGrant := errs.Invalid("invalid_cross_space_flow_grant", "请选择关系范围内包含可联动状态或节点的流程")
	if len(ids) == 0 || !validSyncIDs(ids, 80) {
		return nil, nil, badGrant
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	byID := indexSyncValues(catalog.Workflows, func(workflow CrossSpaceFlowWorkflow) string { return workflow.ID })
	workflows := make([]CrossSpaceFlowWorkflow, 0, len(ids))
	for _, id := range ids {
		item, exists := byID[id]
		if !exists {
			return nil, nil, badGrant
		}
		// Stable ordering makes equivalent consent saves independent of editor ordering.
		slices.SortFunc(item.Statuses, func(a, b CrossSpaceFlowItem) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(item.Nodes, func(a, b CrossSpaceFlowItem) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(item.Transitions, func(a, b CrossSpaceFlowTransition) int {
			if order := cmp.Compare(a.From, b.From); order != 0 {
				return order
			}
			return cmp.Compare(a.To, b.To)
		})
		workflows = append(workflows, item)
	}
	return ids, workflows, nil
}

func CrossSpaceFlowGrantCurrent(grant CrossSpaceFlowGrant, catalog FlowCatalog) bool {
	if !grant.Enabled || len(grant.Workflows) == 0 || len(grant.Workflows) != len(grant.WorkflowIDs) {
		return false
	}
	byID := indexSyncValues(catalog.Workflows, func(workflow CrossSpaceFlowWorkflow) string { return workflow.ID })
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

func NormalizeCrossSpaceFlowRules(input, previous []CrossSpaceFlowRule) ([]CrossSpaceFlowRule, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > 80 {
		return nil, InvalidCrossSpaceFlowRules()
	}
	type flowGuard struct {
		source     CrossSpaceFlowSource
		workflowID string
		fromStatus string
		toStatus   string
		nodeID     string
		mode       string
	}
	prior := indexSyncValues(previous, func(rule CrossSpaceFlowRule) string { return rule.ID })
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
		if !ValidText(rule.Name, 120) || used[guard] || !validCrossSpaceFlowRuleMode(rule.Mode) || !validCrossSpaceFlowSource(rule.Source) ||
			!validCrossSpaceFlowTarget(rule.Target) {
			return nil, InvalidCrossSpaceFlowRules()
		}
		if rule.ID == "" {
			id, err := platformid.NewString()
			if err != nil {
				return nil, err
			}
			rule.ID = id
		} else if _, exists := prior[rule.ID]; !exists || seen[rule.ID] {
			return nil, InvalidCrossSpaceFlowRules()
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
	if !ValidIdentifier(target.WorkflowID) {
		return false
	}
	if target.NodeID != "" {
		return target.FromStatusID == "" && target.ToStatusID == "" && ValidIdentifier(target.NodeID)
	}
	return validCrossSpaceFlowTransition(target.FromStatusID, target.ToStatusID)
}

func validCrossSpaceFlowTransition(from, to string) bool {
	return from != to && ValidIdentifier(from) && ValidIdentifier(to)
}

func validCrossSpaceFlowSource(source CrossSpaceFlowSource) bool {
	if !ValidIdentifier(source.WorkflowID) {
		return false
	}
	switch source.Kind {
	case CrossSpaceFlowStatusTransition:
		return source.NodeID == "" && validCrossSpaceFlowTransition(source.FromStatusID, source.ToStatusID)
	case CrossSpaceFlowNodeActivated, CrossSpaceFlowNodeCompleted:
		return source.FromStatusID == "" && source.ToStatusID == "" && ValidIdentifier(source.NodeID)
	default:
		return false
	}
}

func InvalidCrossSpaceFlowRules() error {
	return errs.Invalid("invalid_cross_space_flow_rules", "请选择有效的联动方式、已授权的来源步骤和对应的目标步骤，同一方式的条件不能重复")
}

func CrossSpaceFlowRuleSourceAllowed(rule CrossSpaceFlowRule, workflows []CrossSpaceFlowWorkflow) bool {
	source := rule.Source
	if !validCrossSpaceFlowRuleMode(rule.Mode) || !validCrossSpaceFlowSource(source) {
		return false
	}
	for _, workflow := range workflows {
		if workflow.ID != source.WorkflowID {
			continue
		}
		if source.Kind == CrossSpaceFlowStatusTransition {
			return slices.Contains(workflow.Transitions, CrossSpaceFlowTransition{From: source.FromStatusID, To: source.ToStatusID})
		}
		return slices.ContainsFunc(workflow.Nodes, func(node CrossSpaceFlowItem) bool {
			return node.ID == source.NodeID && (source.Kind == CrossSpaceFlowNodeActivated || !node.Automatic || rule.Mode == CrossSpaceFlowPrerequisite)
		})
	}
	return false
}

func CrossSpaceFlowTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
	return matchCrossSpaceFlowTarget(target, workflows, true)
}

func CrossSpaceFlowPrerequisiteTargetAllowed(target CrossSpaceFlowTarget, workflows []CrossSpaceFlowWorkflow) bool {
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
			return slices.Contains(workflow.Transitions, CrossSpaceFlowTransition{From: target.FromStatusID, To: target.ToStatusID})
		}
	}
	return false
}

func CrossSpaceFlowRuleTargetAllowed(rule CrossSpaceFlowRule, catalog FlowCatalog) bool {
	switch rule.Mode {
	case "":
		return CrossSpaceFlowTargetAllowed(rule.Target, catalog.TargetWorkflows)
	case CrossSpaceFlowPrerequisite:
		return CrossSpaceFlowPrerequisiteTargetAllowed(rule.Target, catalog.PrerequisiteTargetWorkflows)
	default:
		return false
	}
}

func CrossSpaceFlowRuleValid(rule CrossSpaceFlowRule, grant CrossSpaceFlowGrant, sourceCatalog, targetCatalog FlowCatalog) bool {
	return CrossSpaceFlowGrantCurrent(grant, sourceCatalog) &&
		CrossSpaceFlowRuleSourceAllowed(rule, grant.Workflows) && CrossSpaceFlowRuleTargetAllowed(rule, targetCatalog)
}
