package model

import (
	"cmp"
	"reflect"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

func (catalog NodeSyncCatalog) SourceNodes() []CrossSpaceNodeSyncCatalogNode {
	result := slices.Clone(catalog.Nodes)
	for i := range result {
		result[i].TargetRoles = nil
	}
	return result
}

func CompareCrossSpaceNodeSyncRefs(a, b CrossSpaceNodeSyncNodeRef) int {
	return cmp.Or(cmp.Compare(a.WorkflowID, b.WorkflowID), cmp.Compare(a.NodeID, b.NodeID))
}

func validCrossSpaceNodeSyncRef(ref CrossSpaceNodeSyncNodeRef) bool {
	return ValidIdentifier(ref.WorkflowID) && ValidIdentifier(ref.NodeID)
}

func ResolveCrossSpaceNodeSyncGrant(input []CrossSpaceNodeSyncGrantNode, catalog NodeSyncCatalog) ([]CrossSpaceNodeSyncGrantScope, error) {
	badGrant := errs.Invalid("invalid_cross_space_node_sync_grant", "请选择关系范围内可同步的流程节点，每次最多授权 80 个节点")
	if len(input) == 0 || len(input) > maxCrossSpaceNodeSyncEntries {
		return nil, badGrant
	}
	scopes := make([]CrossSpaceNodeSyncGrantScope, 0, len(input))
	seen := make(map[CrossSpaceNodeSyncNodeRef]bool, len(input))
	for _, grant := range input {
		ref := grant.CrossSpaceNodeSyncNodeRef
		node, exists := catalog.ByRef[ref]
		if !validCrossSpaceNodeSyncRef(ref) || !exists || seen[ref] {
			return nil, badGrant
		}
		seen[ref] = true
		scopes = append(scopes, CrossSpaceNodeSyncGrantScope{CrossSpaceNodeSyncGrantNode: grant, Assignment: node.Assignment})
	}
	slices.SortFunc(scopes, func(a, b CrossSpaceNodeSyncGrantScope) int {
		return CompareCrossSpaceNodeSyncRefs(a.CrossSpaceNodeSyncNodeRef, b.CrossSpaceNodeSyncNodeRef)
	})
	return scopes, nil
}

func CrossSpaceNodeSyncGrantCurrent(grant CrossSpaceNodeSyncGrant, catalog NodeSyncCatalog) bool {
	if !grant.Enabled || len(grant.Scopes) == 0 {
		return false
	}
	for _, scope := range grant.Scopes {
		node, exists := catalog.ByRef[scope.CrossSpaceNodeSyncNodeRef]
		if !exists || !reflect.DeepEqual(node.Assignment, scope.Assignment) {
			return false
		}
	}
	return true
}

func InvalidCrossSpaceNodeSyncRules() error {
	return errs.Invalid("invalid_cross_space_node_sync_rules", "请配置有效的节点同步规则、已授权的数据项及目标角色，每个来源与目标组合只能配置一次")
}

func NormalizeCrossSpaceNodeSyncRules(input, previous []CrossSpaceNodeSyncRule) ([]CrossSpaceNodeSyncRule, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > maxCrossSpaceNodeSyncEntries {
		return nil, InvalidCrossSpaceNodeSyncRules()
	}
	type nodePair struct {
		source, target CrossSpaceNodeSyncNodeRef
	}
	previousIDs := indexSyncValues(previous, func(rule CrossSpaceNodeSyncRule) string { return rule.ID })
	seenIDs := make(map[string]bool, len(input))
	usedPairs := make(map[nodePair]bool, len(input))
	result := make([]CrossSpaceNodeSyncRule, 0, len(input))
	for _, rule := range input {
		rule.Name = strings.TrimSpace(rule.Name)
		pair := nodePair{rule.Source, rule.Target}
		if !ValidText(rule.Name, 120) || !validCrossSpaceNodeSyncRef(rule.Source) || !validCrossSpaceNodeSyncRef(rule.Target) ||
			(rule.TargetRoleID != "" && !ValidIdentifier(rule.TargetRoleID)) || usedPairs[pair] ||
			(rule.Mode != CrossSpaceNodeSyncAssignees && rule.Mode != CrossSpaceNodeSyncAssigneesAndSchedule) {
			return nil, InvalidCrossSpaceNodeSyncRules()
		}
		if rule.ID == "" {
			id, err := platformid.NewString()
			if err != nil {
				return nil, err
			}
			rule.ID = id
		} else {
			previous, exists := previousIDs[rule.ID]
			if !exists || seenIDs[rule.ID] {
				return nil, InvalidCrossSpaceNodeSyncRules()
			}
			rule.TargetAssignment = previous.TargetAssignment
		}
		seenIDs[rule.ID], usedPairs[pair] = true, true
		result = append(result, rule)
	}
	slices.SortFunc(result, func(a, b CrossSpaceNodeSyncRule) int { return cmp.Compare(a.ID, b.ID) })
	return result, nil
}

func crossSpaceNodeSyncRuleSourceAllowed(rule CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, targetMilestone bool) bool {
	return slices.ContainsFunc(grant.Scopes, func(scope CrossSpaceNodeSyncGrantScope) bool {
		return scope.CrossSpaceNodeSyncNodeRef == rule.Source &&
			(rule.Mode == CrossSpaceNodeSyncAssignees || (rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule && scope.IncludeSchedule && scope.Assignment.Milestone == targetMilestone))
	})
}

func CrossSpaceNodeSyncRulesAllowed(rules []CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, target NodeSyncCatalog) bool {
	for _, rule := range rules {
		assignment, allowed := CrossSpaceNodeSyncRuleTarget(rule, grant, target)
		if !allowed || !reflect.DeepEqual(assignment, rule.TargetAssignment) {
			return false
		}
	}
	return true
}

func CrossSpaceNodeSyncRuleTarget(rule CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, target NodeSyncCatalog) (CrossSpaceNodeSyncAssignment, bool) {
	node, exists := target.ByRef[rule.Target]
	if !exists || !crossSpaceNodeSyncRuleSourceAllowed(rule, grant, node.Milestone) {
		return CrossSpaceNodeSyncAssignment{}, false
	}
	if node.AssigneeMode == "role_linked" {
		if !slices.ContainsFunc(node.TargetRoles, func(role CrossSpaceNodeSyncCatalogRole) bool { return role.ID == rule.TargetRoleID }) {
			return CrossSpaceNodeSyncAssignment{}, false
		}
	} else if rule.TargetRoleID != "" {
		return CrossSpaceNodeSyncAssignment{}, false
	}
	return node.Assignment, true
}
