package store

import (
	"cmp"
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
)

type crossSpaceNodeSyncCatalog struct {
	revision int64
	nodes    []CrossSpaceNodeSyncCatalogNode
	byRef    map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode
}

func loadCrossSpaceNodeSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossSpaceNodeSyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossSpaceNodeSyncCatalog{}, nil
	}
	if err != nil {
		return crossSpaceNodeSyncCatalog{}, err
	}
	if kind.Disabled {
		return crossSpaceNodeSyncCatalog{revision: revision}, nil
	}
	resolveProjectNodeResources(&definition)
	roles := indexBy(definition.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	workflows := indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })
	var nodes []CrossSpaceNodeSyncCatalogNode
	byRef := make(map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode)
	for _, workflowID := range kind.WorkflowIDs {
		workflow := workflows[workflowID]
		if workflow.NodeFlow == nil || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, workflowID)) {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Restricted || node.Completion == automaticNodeCompletion {
				continue
			}
			entry := CrossSpaceNodeSyncCatalogNode{
				CrossSpaceNodeSyncNodeRef: CrossSpaceNodeSyncNodeRef{WorkflowID: workflowID, NodeID: node.ID},
				WorkflowName:              workflow.Name, NodeName: node.Name, AssigneeMode: effectiveNodeAssigneeMode(node), Milestone: node.Milestone,
			}
			entry.assignment.Mode = entry.AssigneeMode
			entry.assignment.Milestone = node.Milestone
			for _, roleID := range node.RoleIDs {
				role, exists := roles[roleID]
				if exists && slices.Contains(kind.RoleIDs, roleID) {
					entry.assignment.Roles = append(entry.assignment.Roles, crossSpaceNodeSyncAssignmentRole{ID: role.ID, Multiple: role.Multiple})
					if entry.AssigneeMode == NodeAssigneeModeRoleLinked {
						entry.TargetRoles = append(entry.TargetRoles, CrossSpaceNodeSyncCatalogRole{ID: role.ID, Name: role.Name, Multiple: role.Multiple})
					}
				}
			}
			if entry.AssigneeMode == NodeAssigneeModeRoleLinked && len(entry.TargetRoles) == 0 {
				continue
			}
			slices.SortFunc(entry.assignment.Roles, func(a, b crossSpaceNodeSyncAssignmentRole) int { return cmp.Compare(a.ID, b.ID) })
			nodes = append(nodes, entry)
			byRef[entry.CrossSpaceNodeSyncNodeRef] = entry
		}
	}
	slices.SortFunc(nodes, func(a, b CrossSpaceNodeSyncCatalogNode) int {
		return compareCrossSpaceNodeSyncRefs(a.CrossSpaceNodeSyncNodeRef, b.CrossSpaceNodeSyncNodeRef)
	})
	return crossSpaceNodeSyncCatalog{revision: revision, nodes: nodes, byRef: byRef}, nil
}

func (catalog crossSpaceNodeSyncCatalog) sourceNodes() []CrossSpaceNodeSyncCatalogNode {
	result := slices.Clone(catalog.nodes)
	for i := range result {
		result[i].TargetRoles = nil
	}
	return result
}

func compareCrossSpaceNodeSyncRefs(a, b CrossSpaceNodeSyncNodeRef) int {
	return cmp.Or(cmp.Compare(a.WorkflowID, b.WorkflowID), cmp.Compare(a.NodeID, b.NodeID))
}

func validCrossSpaceNodeSyncRef(ref CrossSpaceNodeSyncNodeRef) bool {
	return configIdentifier.MatchString(ref.WorkflowID) && configIdentifier.MatchString(ref.NodeID)
}

func resolveCrossSpaceNodeSyncGrant(input []CrossSpaceNodeSyncGrantNode, catalog crossSpaceNodeSyncCatalog) ([]crossSpaceNodeSyncGrantScope, error) {
	badGrant := invalid("invalid_cross_space_node_sync_grant", "请选择关系范围内可同步的流程节点，每次最多授权 80 个节点")
	if len(input) == 0 || len(input) > maxCrossSpaceNodeSyncEntries {
		return nil, badGrant
	}
	scopes := make([]crossSpaceNodeSyncGrantScope, 0, len(input))
	seen := make(map[CrossSpaceNodeSyncNodeRef]bool, len(input))
	for _, grant := range input {
		ref := grant.CrossSpaceNodeSyncNodeRef
		node, exists := catalog.byRef[ref]
		if !validCrossSpaceNodeSyncRef(ref) || !exists || seen[ref] {
			return nil, badGrant
		}
		seen[ref] = true
		scopes = append(scopes, crossSpaceNodeSyncGrantScope{CrossSpaceNodeSyncGrantNode: grant, Assignment: node.assignment})
	}
	slices.SortFunc(scopes, func(a, b crossSpaceNodeSyncGrantScope) int {
		return compareCrossSpaceNodeSyncRefs(a.CrossSpaceNodeSyncNodeRef, b.CrossSpaceNodeSyncNodeRef)
	})
	return scopes, nil
}

func crossSpaceNodeSyncGrantCurrent(grant CrossSpaceNodeSyncGrant, catalog crossSpaceNodeSyncCatalog) bool {
	if !grant.Enabled || len(grant.scopes) == 0 {
		return false
	}
	for _, scope := range grant.scopes {
		node, exists := catalog.byRef[scope.CrossSpaceNodeSyncNodeRef]
		if !exists || !reflect.DeepEqual(node.assignment, scope.Assignment) {
			return false
		}
	}
	return true
}

func invalidCrossSpaceNodeSyncRules() error {
	return invalid("invalid_cross_space_node_sync_rules", "请配置有效的节点同步规则、已授权的数据项及目标角色，每个来源与目标组合只能配置一次")
}

func normalizeCrossSpaceNodeSyncRules(input, previous []CrossSpaceNodeSyncRule) ([]CrossSpaceNodeSyncRule, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > maxCrossSpaceNodeSyncEntries {
		return nil, invalidCrossSpaceNodeSyncRules()
	}
	type nodePair struct {
		source, target CrossSpaceNodeSyncNodeRef
	}
	previousIDs := indexBy(previous, func(rule CrossSpaceNodeSyncRule) string { return rule.ID })
	seenIDs := make(map[string]bool, len(input))
	usedPairs := make(map[nodePair]bool, len(input))
	result := make([]CrossSpaceNodeSyncRule, 0, len(input))
	for _, rule := range input {
		rule.Name = strings.TrimSpace(rule.Name)
		pair := nodePair{rule.Source, rule.Target}
		if !configText(rule.Name, 120) || !validCrossSpaceNodeSyncRef(rule.Source) || !validCrossSpaceNodeSyncRef(rule.Target) ||
			(rule.TargetRoleID != "" && !configIdentifier.MatchString(rule.TargetRoleID)) || usedPairs[pair] ||
			(rule.Mode != CrossSpaceNodeSyncAssignees && rule.Mode != CrossSpaceNodeSyncAssigneesAndSchedule) {
			return nil, invalidCrossSpaceNodeSyncRules()
		}
		if rule.ID == "" {
			id, err := newSystemID()
			if err != nil {
				return nil, err
			}
			rule.ID = id
		} else {
			previous, exists := previousIDs[rule.ID]
			if !exists || seenIDs[rule.ID] {
				return nil, invalidCrossSpaceNodeSyncRules()
			}
			rule.targetAssignment = previous.targetAssignment
		}
		seenIDs[rule.ID], usedPairs[pair] = true, true
		result = append(result, rule)
	}
	slices.SortFunc(result, func(a, b CrossSpaceNodeSyncRule) int { return cmp.Compare(a.ID, b.ID) })
	return result, nil
}

func crossSpaceNodeSyncRuleSourceAllowed(rule CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, targetMilestone bool) bool {
	return slices.ContainsFunc(grant.scopes, func(scope crossSpaceNodeSyncGrantScope) bool {
		return scope.CrossSpaceNodeSyncNodeRef == rule.Source &&
			(rule.Mode == CrossSpaceNodeSyncAssignees || (rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule && scope.IncludeSchedule && scope.Assignment.Milestone == targetMilestone))
	})
}

func crossSpaceNodeSyncRulesAllowed(rules []CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, target crossSpaceNodeSyncCatalog) bool {
	for _, rule := range rules {
		assignment, allowed := crossSpaceNodeSyncRuleTarget(rule, grant, target)
		if !allowed || !reflect.DeepEqual(assignment, rule.targetAssignment) {
			return false
		}
	}
	return true
}

func crossSpaceNodeSyncRuleTarget(rule CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, target crossSpaceNodeSyncCatalog) (crossSpaceNodeSyncAssignment, bool) {
	node, exists := target.byRef[rule.Target]
	if !exists || !crossSpaceNodeSyncRuleSourceAllowed(rule, grant, node.Milestone) {
		return crossSpaceNodeSyncAssignment{}, false
	}
	if node.AssigneeMode == NodeAssigneeModeRoleLinked {
		if !slices.ContainsFunc(node.TargetRoles, func(role CrossSpaceNodeSyncCatalogRole) bool { return role.ID == rule.TargetRoleID }) {
			return crossSpaceNodeSyncAssignment{}, false
		}
	} else if rule.TargetRoleID != "" {
		return crossSpaceNodeSyncAssignment{}, false
	}
	return node.assignment, true
}
