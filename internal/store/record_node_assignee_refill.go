package store

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
)

func refillRecordNodeAssigneeDefaults(ctx context.Context, access recordAccess, before, after Record,
	beforeLineKey, afterLineKey string) (map[string][]string, error) {
	planned, err := planRecordNodeAssigneeRefills(ctx, access, before, after, beforeLineKey, afterLineKey)
	if err != nil {
		return nil, err
	}
	return initializeRecordNodeAssignees(ctx, access.tx, access.actor.TenantID, access.projectID, after.ID, planned)
}

// Plan against the current workflow pin and stored rosters. Submit commands
// that also advance node attempts call this after storing the new attempt state.
// An unchanged business line can omit both routing keys.
func planRecordNodeAssigneeRefills(ctx context.Context, access recordAccess, before, after Record,
	beforeLineKey, afterLineKey string) (map[string][]string, error) {
	return planRecordNodeAssigneeRefillsWithState(ctx, access, before, after, beforeLineKey, afterLineKey, nil)
}

func planRecordNodeAssigneeRefillsWithState(ctx context.Context, access recordAccess, before, after Record,
	beforeLineKey, afterLineKey string, candidateState *recordNodeState) (map[string][]string, error) {
	if !after.HasNodeFlow || after.ArchivedAt != nil ||
		(beforeLineKey == afterLineKey && maps.EqualFunc(before.Values, after.Values, func(left, right json.RawMessage) bool { return bytes.Equal(left, right) }) &&
			maps.EqualFunc(before.RoleAssignments, after.RoleAssignments, slices.Equal[[]string])) {
		return nil, nil
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, after.ID)
	if err != nil || flow == nil || flow.NodeFlow == nil || after.Status == flow.NodeFlow.CompletedStatusID {
		return nil, err
	}
	var candidates []ProjectWorkflowNode
	for _, node := range flow.NodeFlow.Nodes {
		if node.AssigneeDefaults != nil && editableRecordNodeAssignees(node, after, *flow, nodeInactive, true) &&
			nodeAssigneeDefaultInputsChanged(node, before, after, beforeLineKey, afterLineKey) {
			candidates = append(candidates, node)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	stored, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, after.ID)
	if err != nil {
		return nil, err
	}
	candidates = slices.DeleteFunc(candidates, func(node ProjectWorkflowNode) bool { return len(stored[node.ID]) != 0 })
	if len(candidates) == 0 {
		return nil, nil
	}
	if candidateState == nil {
		state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, after.ID, candidates)
		if err != nil {
			return nil, err
		}
		candidateState = &state
	}
	current := candidateState.currentAttempts()
	candidates = slices.DeleteFunc(candidates, func(node ProjectWorkflowNode) bool {
		index, exists := current[node.ID]
		return exists && !editableRecordNodeAssignees(node, after, *flow, candidateState.Attempts[index].State, true)
	})
	if slices.ContainsFunc(candidates, nodeAssigneeDefaultsUseConditionFields) {
		fields, err := access.fieldPolicies(ctx, after.TypeID)
		if err != nil {
			return nil, err
		}
		// A roster can reveal which pinned rule matched. Skip the full policy
		// when any condition field is no longer publicly readable.
		candidates = slices.DeleteFunc(candidates, func(node ProjectWorkflowNode) bool {
			return nodeAssigneeDefaultsUseRestrictedField(node, fields)
		})
	}
	if beforeLineKey == "" && afterLineKey == "" && before.BusinessLineID == after.BusinessLineID && after.BusinessLineID != "" &&
		slices.ContainsFunc(candidates, nodeAssigneeDefaultsUseBusinessLine) {
		afterLineKey, err = readHistoricalRecordBusinessLineRoutingKey(ctx, tx, tenantID, projectID, after.ID)
		if err != nil {
			return nil, err
		}
	}
	var bindings map[string][]string
	if slices.ContainsFunc(candidates, func(node ProjectWorkflowNode) bool { return effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect }) {
		snapshot, err := access.loadRecordRoleDefaults(ctx)
		if err != nil {
			return nil, err
		}
		bindings = snapshot.bindings
	}
	planned := make(map[string][]string)
	for _, node := range candidates {
		members, err := resolveNodeAssigneeDefaults(node, after, afterLineKey, bindings)
		if err != nil {
			return nil, err
		}
		if len(members) != 0 {
			planned[node.ID] = members
		}
	}
	return planned, nil
}

func nodeAssigneeDefaultInputsChanged(node ProjectWorkflowNode, before, after Record, beforeLineKey, afterLineKey string) bool {
	if beforeLineKey != afterLineKey && nodeAssigneeDefaultsUseBusinessLine(node) {
		return true
	}
	usesRoleScope := effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleScope
	roleMembersChanged := func(roleID string) bool {
		previous, current := before.RoleAssignments[roleID], after.RoleAssignments[roleID]
		return !slices.Equal(previous, current) &&
			!slices.Equal(slices.Sorted(slices.Values(previous)), slices.Sorted(slices.Values(current)))
	}
	for _, rule := range node.AssigneeDefaults.Rules {
		for _, condition := range rule.Conditions {
			previous, current := before.Values[condition.FieldID], after.Values[condition.FieldID]
			if !bytes.Equal(previous, current) && nodeAssigneeConditionValue(previous) != nodeAssigneeConditionValue(current) {
				return true
			}
		}
		if usesRoleScope && slices.ContainsFunc(rule.RoleIDs, roleMembersChanged) {
			return true
		}
	}
	fallback := node.AssigneeDefaults.Fallback
	return usesRoleScope && fallback != nil && slices.ContainsFunc(fallback.RoleIDs, roleMembersChanged)
}

func nodeAssigneeDefaultsUseBusinessLine(node ProjectWorkflowNode) bool {
	return slices.ContainsFunc(node.AssigneeDefaults.Rules, func(rule NodeAssigneeDefaultRule) bool {
		return rule.BusinessLineKey != ""
	})
}

func nodeAssigneeDefaultsUseConditionFields(node ProjectWorkflowNode) bool {
	return slices.ContainsFunc(node.AssigneeDefaults.Rules, func(rule NodeAssigneeDefaultRule) bool {
		return len(rule.Conditions) != 0
	})
}

func nodeAssigneeDefaultsUseRestrictedField(node ProjectWorkflowNode, fields map[string]recordFieldAccess) bool {
	for _, rule := range node.AssigneeDefaults.Rules {
		for _, condition := range rule.Conditions {
			field, exists := fields[condition.FieldID]
			if !exists || len(field.read.roles) != 0 || len(field.read.groups) != 0 {
				return true
			}
		}
	}
	return false
}

func nodeAssigneeConditionValue(raw json.RawMessage) any {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	switch value.(type) {
	case bool, string:
		return value
	default:
		return nil
	}
}
