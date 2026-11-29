package store

import (
	"context"
	"encoding/json"
	"errors"
)

func projectRecordNodeCapabilities(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot, state recordNodeState, result *RecordNodeFlow) error {
	if record.ArchivedAt != nil || access.actor.IsApplication() || (!access.admin && !access.projectEditor) || result.State != nodeActive {
		return nil
	}
	// These hints describe current access. The write command still locks and rechecks it.
	access.writing = false
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	allowed, err := action.allows(ctx, access, record, action.policy.Transition, false)
	if err != nil || !allowed {
		return err
	}
	delegationRole, err := resolveBusinessLineNodeGrant(ctx, access, record)
	if err != nil {
		return err
	}
	var predecessorBlock string
	err = validateTaskPredecessors(ctx, access.tx, access.actor.TenantID, access.projectID, record, true, false)
	if err == nil && statusCategory(record.Workflow, record.Status) == "todo" {
		err = validatePlanActivityPredecessors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, "", true, false)
	}
	if err != nil {
		var domain *Error
		if !errors.As(err, &domain) || (domain.Code != "task_predecessors_incomplete" && domain.Code != "plan_activity_predecessors_incomplete_for_start") {
			return err
		}
		predecessorBlock = domain.Message
	}
	current := state.currentAttempts()
	var graph recordNodeGraph
	if delegationRole == businessLineNodeAdmin {
		graph = compileRecordNodeGraph(*flow.NodeFlow)
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		if node.State != nodeActive {
			continue
		}
		definition := flow.NodeFlow.Nodes[i]
		if definition.Completion == automaticNodeCompletion {
			continue
		}
		eligible := make(map[string]bool, len(node.AssigneeIDs))
		for _, id := range node.AssigneeIDs {
			eligible[id] = true
		}
		allAssigned := recordNodeAssigneesReady(definition, record.RoleAssignments, eligible)
		assigned := eligible[access.actor.MemberID]
		delegated := canBusinessLineDelegateNodeAction(delegationRole, definition)
		if !assigned && !delegated {
			node.BlockingReason = recordNodeOwnerRequired(definition).Error()
			continue
		}
		for _, target := range definition.ReturnToNodeIDs {
			if state.canReturn(current, node.NodeID, target) &&
				(assigned || graph.delegatedReturnAllowed(state, current, target, delegationRole)) {
				node.ReturnTargetNodeIDs = append(node.ReturnTargetNodeIDs, target)
			}
		}
		var already, completes bool
		if assigned {
			already, completes = recordNodeConfirmation(state.Attempts[current[node.NodeID]], access.actor.MemberID, definition.Completion, eligible)
		}
		finishBlock := ""
		normalFinish := completes && (definition.Completion != "all" || allAssigned)
		if predecessorBlock == "" && (normalFinish || delegated) {
			err := validatePlanActivityPredecessors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, node.NodeID, false, true)
			if err != nil {
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != "plan_activity_predecessors_incomplete_for_finish" {
					return err
				}
				finishBlock = domain.Message
			}
			if finishBlock == "" {
				err := access.requireRecordNodeWorkTime(ctx, record.ID, definition, node.Attempt)
				if err != nil {
					var domain *Error
					if !errors.As(err, &domain) || domain.Code != recordNodeWorkTimeRequiredCode {
						return err
					}
					finishBlock = domain.Message
				}
			}
		}
		node.CanOverrideConfirmation = delegated && predecessorBlock == "" && finishBlock == ""
		switch {
		case !assigned && predecessorBlock != "":
			node.BlockingReason = predecessorBlock
		case !assigned && finishBlock != "":
			node.BlockingReason = finishBlock
		case !assigned:
			// A delegate can use the explicit override, while normal votes still require assignment.
		case definition.Completion == "all" && !allAssigned:
			node.BlockingReason = recordNodeOwnerUnassigned(definition).Error()
		case predecessorBlock != "":
			node.BlockingReason = predecessorBlock
		case completes && finishBlock != "":
			node.BlockingReason = finishBlock
		case already && !completes:
			node.BlockingReason = "已确认本轮节点，正在等待其他成员会签"
		default:
			node.CanConfirm, node.ConfirmationCompletes = true, completes
			if definition.Conclusion != nil {
				node.ConclusionRequired = true
				node.CompletingConclusionIDs, node.OverallConclusionRequired = previewRecordNodeConclusion(
					definition, state.Attempts[current[node.NodeID]], eligible, access.actor.MemberID, completes)
			}
		}
		form := result.Forms[definition.FormID]
		if (!node.ConfirmationCompletes && !node.CanOverrideConfirmation) || form == nil {
			continue
		}
		for _, field := range form.Fields {
			err := access.checkPinnedFieldWrites(ctx, record, form, map[string]json.RawMessage{field.ID: nil})
			if err == nil {
				if node.ConfirmationCompletes {
					node.WritableFieldIDs = append(node.WritableFieldIDs, field.ID)
				}
				if node.CanOverrideConfirmation {
					node.OverrideWritableFieldIDs = append(node.OverrideWritableFieldIDs, field.ID)
				}
				continue
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "field_write_forbidden" {
				return err
			}
		}
	}
	return nil
}
