package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

// Default rules select a roster before membership and record visibility are applied.
// A matching rule with an empty roster still counts as a match.
func resolveNodeAssigneeDefaults(node ProjectWorkflowNode, record Record, businessLineKey string, bindings map[string][]string) ([]string, error) {
	mode := effectiveNodeAssigneeMode(node)
	defaults := node.AssigneeDefaults
	if defaults == nil || node.Completion == automaticNodeCompletion || (mode != NodeAssigneeModeDirect && mode != NodeAssigneeModeRoleScope) {
		return nil, nil
	}
	selected := make(map[string]struct{})
	addMembers := func(bindingKey string, roleIDs []string) {
		if mode == NodeAssigneeModeDirect {
			for _, member := range bindings[bindingKey] {
				selected[member] = struct{}{}
			}
			return
		}
		for _, role := range roleIDs {
			if slices.Contains(node.RoleIDs, role) {
				for _, member := range record.RoleAssignments[role] {
					selected[member] = struct{}{}
				}
			}
		}
	}
	matched := false
	for _, rule := range defaults.Rules {
		if !recordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, record.Values) {
			continue
		}
		matched = true
		addMembers(rule.BindingKey, rule.RoleIDs)
		if defaults.Mode != NodeAssigneeDefaultsUnion {
			break
		}
	}
	if !matched && defaults.Fallback != nil {
		addMembers(defaults.Fallback.BindingKey, defaults.Fallback.RoleIDs)
	}
	if len(selected) > maxRecordNodeAssignees {
		return nil, invalid("node_assignee_default_limit", "节点默认负责人不能超过 50 人")
	}
	return slices.Sorted(maps.Keys(selected)), nil
}

func (access recordAccess) planRecordNodeAssigneeDefaults(ctx context.Context, flow recordFlowSnapshot, record Record, businessLineKey string) (map[string][]string, error) {
	if flow.NodeFlow == nil {
		return nil, nil
	}
	var bindings map[string][]string
	if slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
		return node.AssigneeDefaults != nil && effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect
	}) {
		snapshot, err := access.loadRecordRoleDefaults(ctx)
		if err != nil {
			return nil, err
		}
		bindings = snapshot.bindings
	}
	var planned map[string][]string
	for _, node := range flow.NodeFlow.Nodes {
		members, err := resolveNodeAssigneeDefaults(node, record, businessLineKey, bindings)
		if err != nil {
			return nil, err
		}
		if len(members) > 0 {
			if planned == nil {
				planned = make(map[string][]string)
			}
			planned[node.ID] = members
		}
	}
	return planned, nil
}

func initializeRecordNodeAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, planned map[string][]string) (map[string][]string, error) {
	if len(planned) == 0 {
		return nil, nil
	}
	candidates := make(map[string]struct{})
	for _, members := range planned {
		for _, member := range members {
			candidates[member] = struct{}{}
		}
	}
	editors, err := recordNodeAssignableEditors(ctx, tx, tenantID, projectID, recordID, slices.Collect(maps.Keys(candidates)))
	if err != nil {
		return nil, err
	}
	eligible := make(map[string]struct{}, len(editors))
	for _, editor := range editors {
		eligible[editor] = struct{}{}
	}
	filtered := make(map[string][]string)
	for nodeID, members := range planned {
		for _, member := range members {
			if _, visible := eligible[member]; visible {
				filtered[nodeID] = append(filtered[nodeID], member)
			}
		}
	}
	return filtered, insertRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID, filtered)
}
