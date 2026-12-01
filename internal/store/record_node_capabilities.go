package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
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
		attempt := state.Attempts[current[node.NodeID]]
		var already, completes bool
		var completingConclusions []string
		var overallConclusionRequired bool
		var evidence recordNodeConclusionEvidence
		if assigned {
			already, completes = recordNodeConfirmation(attempt, access.actor.MemberID, definition.Completion, eligible)
			if completes {
				evidence, err = access.loadRecordNodeConclusionEvidence(ctx, record.ID, definition)
				if err != nil {
					return err
				}
			}
			completingConclusions, overallConclusionRequired = previewRecordNodeConclusion(
				definition, attempt, eligible, access.actor.MemberID, completes, evidence)
		}
		canComplete := completes && (definition.Conclusion == nil || len(completingConclusions) > 0)
		finishBlock := ""
		normalFinish := canComplete && (definition.Completion != "all" || allAssigned)
		if predecessorBlock == "" && (normalFinish || delegated) {
			err := validatePlanActivityPredecessors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, node.NodeID, false, true)
			if err == nil {
				err = access.requireRecordNodeCompletionRequirements(ctx, record, definition, node.Attempt)
			}
			if err != nil {
				var domain *Error
				if !errors.As(err, &domain) {
					return err
				}
				switch domain.Code {
				case "plan_activity_predecessors_incomplete_for_finish", crossSpaceFlowPrerequisiteUnmetCode,
					"plan_deliverable_incomplete", planDeliverableConclusionUnmetCode, reviewIssuesOpenCode, recordNodeWorkTimeRequiredCode:
					finishBlock = domain.Message
				default:
					return err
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
		case completes && (!canComplete || finishBlock != "") &&
			!recordNodeCanConfirmWithoutClosing(definition, attempt, eligible, access.actor.MemberID, already, overallConclusionRequired, evidence):
			node.BlockingReason = finishBlock
			if node.BlockingReason == "" {
				node.BlockingReason = "整体结论尚未通过"
			}
		case already && !completes:
			node.BlockingReason = "已确认本轮节点，正在等待其他成员会签"
		default:
			node.CanConfirm, node.ConfirmationCompletes = true, canComplete && finishBlock == ""
			if definition.Conclusion != nil {
				node.ConclusionRequired = true
				node.OverallConclusionRequired = overallConclusionRequired
				if node.ConfirmationCompletes {
					node.CompletingConclusionIDs = completingConclusions
				}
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

func recordNodeCanConfirmWithoutClosing(node ProjectWorkflowNode, attempt RecordNodeAttempt, eligible map[string]bool,
	memberID string, alreadyConfirmed, independentChoice bool, evidence recordNodeConclusionEvidence,
) bool {
	conclusion := node.Conclusion
	if conclusion == nil || !conclusion.RequirePass {
		return false
	}
	// When comments are permitted, even an identical opinion can be changed.
	comment := ""
	if conclusion.Comment != NodeConclusionCommentNone {
		comment = "调整意见"
		for _, vote := range attempt.Votes {
			if vote.MemberID == memberID && vote.RevokedAt == nil && vote.Comment == comment {
				comment = "补充意见"
			}
		}
	}
	canKeepOpen := func(option, overall string) bool {
		result, complete, err := checkRecordNodeConclusion(node, attempt, eligible, memberID,
			RecordNodeActionInput{ConclusionID: option, Comment: comment, OverallConclusionID: overall},
			alreadyConfirmed, true, false, time.Time{}, evidence)
		return err == nil && !complete && result != nil
	}
	for _, option := range conclusion.Options {
		if !independentChoice {
			if canKeepOpen(option.ID, "") {
				return true
			}
			continue
		}
		for _, overall := range conclusion.Options {
			if overall.Outcome == NodeConclusionFailed && canKeepOpen(option.ID, overall.ID) {
				return true
			}
		}
	}
	return false
}
