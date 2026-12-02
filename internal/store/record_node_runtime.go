package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	recordNodeOverrideAction            = "override_confirm"
	recordNodeConfirmationOverrideEvent = "work_item.node_confirmation_overridden"
	nodeConfirmationOverrideReasonField = "node_confirmation_override_reason"
	recordNodeConfirmedEvent            = "work_item.node_confirmed"
	nodeReviewOpinionHistoryField       = "node_review_opinion"
)

func (s *Store) RecordNodeFlow(ctx context.Context, actor Principal, projectID, recordID string) (RecordNodeFlow, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordNodeFlow{}, err
	}
	defer tx.Rollback()
	if _, _, err := projectAccess(ctx, tx, actor, projectID, false); err != nil {
		return RecordNodeFlow{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordNodeFlow{}, err
	}
	record, err := findRecordIncludingArchived(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	result, err := projectNodeFlowForAccess(ctx, access, record, flow, state)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return result, tx.Commit()
}

func projectNodeFlowForAccess(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot, state recordNodeState) (RecordNodeFlow, error) {
	result := projectRecordNodeFlow(record, flow, state)
	result.NodeFlow = *withoutNodeDeliverableGeneration(&result.NodeFlow)
	for id, form := range result.Forms {
		projected, err := access.projectFieldForm(ctx, record, form)
		if err != nil {
			return RecordNodeFlow{}, err
		}
		if projected == nil {
			delete(result.Forms, id)
		} else {
			result.Forms[id] = projected
		}
	}
	if err := projectRecordNodeAssignees(ctx, access, record, flow, &result); err != nil {
		return RecordNodeFlow{}, err
	}
	if err := projectRecordNodeCapabilities(ctx, access, record, flow, state, &result); err != nil {
		return RecordNodeFlow{}, err
	}
	if err := projectRecordNodeLateMarkers(ctx, access, record.ID, state, result.Nodes); err != nil {
		return RecordNodeFlow{}, err
	}
	return result, nil
}

func loadRequiredRecordNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (recordFlowSnapshot, recordNodeState, error) {
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return recordFlowSnapshot{}, recordNodeState{}, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return recordFlowSnapshot{}, recordNodeState{}, missing("record_node_flow_not_found", "当前工作项未使用节点流程")
	}
	state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, recordID, flow.NodeFlow.Nodes)
	if err != nil {
		return recordFlowSnapshot{}, recordNodeState{}, err
	}
	// A preset from a task template can hold the first node before it has any history.
	if len(state.Attempts) != 0 && !slices.ContainsFunc(state.Attempts, func(attempt RecordNodeAttempt) bool { return attempt.NodeID == flow.NodeFlow.StartNodeID }) {
		return recordFlowSnapshot{}, recordNodeState{}, fmt.Errorf("node workflow for work item %q has no start attempt history", recordID)
	}
	return *flow, state, nil
}

func (s *Store) ActOnRecordNode(ctx context.Context, actor Principal, projectID, recordID, nodeID string, input RecordNodeActionInput) (RecordNodeFlow, error) {
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return RecordNodeFlow{}, err
	}
	var result RecordNodeFlow
	err := s.write(ctx, actor, projectID, func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		prepared, err := access.prepareRecordNodeAction(ctx, configRevision, recordID, nodeID, input, false)
		if err != nil {
			return err
		}
		changed, err := prepared.apply(ctx, access)
		if err != nil {
			return err
		}
		record, flow, state := prepared.mutation.record, prepared.flow, prepared.state
		if changed {
			record, err = findRecord(ctx, tx, actor.TenantID, projectID, recordID)
			if err != nil {
				return err
			}
			flow, state, err = loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, recordID)
			if err != nil {
				return err
			}
		}
		result, err = projectNodeFlowForAccess(ctx, access, record, flow, state)
		return err
	})
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return result, nil
}

type preparedRecordNodeAction struct {
	before     Record
	flow       recordFlowSnapshot
	state      recordNodeState
	current    map[string]int
	mutation   recordNodeMutation
	confirming bool
}

func (access recordAccess) prepareRecordNodeAction(ctx context.Context, configRevision int64, recordID, nodeID string,
	input RecordNodeActionInput, batch bool) (*preparedRecordNodeAction, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return nil, err
	}
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	if before.Revision != input.Revision {
		return nil, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	action, err := access.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return nil, err
	}
	if batch {
		if err := action.require(ctx, access, before, action.policy.BatchUpdate, access.writing); err != nil {
			return nil, err
		}
	}
	if err := action.require(ctx, access, before, action.policy.Transition, access.writing); err != nil {
		return nil, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if nodeIndex < 0 {
		return nil, missing("node_not_found", "节点不存在")
	}
	node := flow.NodeFlow.Nodes[nodeIndex]
	if node.Completion == automaticNodeCompletion {
		if node.AutoCompleteOnDeliverables {
			return nil, &Error{Code: "node_automatic_completion_required", Message: "系统会在所需交付物和前置条件全部满足后完成节点", Status: 403}
		}
		return nil, &Error{Code: "node_automatic_completion_required", Message: "自动节点由已授权的联动任务完成", Status: 403}
	}
	current := state.currentAttempts()
	index, exists := current[nodeID]
	if exists && state.Attempts[index].Attempt != input.Attempt {
		return nil, conflict("node_attempt_conflict", "节点已进入别的处理轮次，请刷新后重试")
	}
	if !exists || state.Attempts[index].State != nodeActive {
		return nil, conflict("node_not_active", "只有进行中的节点可执行此操作")
	}
	overriding := input.Action == recordNodeOverrideAction
	var eligible map[string]bool
	var allRolesAssigned bool
	if !overriding {
		var explicit []string
		if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
			sets, err := loadRecordNodeAssigneeSets(ctx, tx, actor.TenantID, projectID, recordID)
			if err != nil {
				return nil, err
			}
			explicit = sets[nodeID]
		}
		eligible, allRolesAssigned, err = resolveRecordNodeAssignees(ctx, tx, actor.TenantID, projectID, recordID, before.RoleAssignments, node, explicit)
		if err != nil {
			return nil, err
		}
	}
	var delegationRole string
	if overriding || (input.Action == "return" && !eligible[actor.MemberID]) {
		delegationRole, err = resolveBusinessLineNodeGrant(ctx, access, before)
		if err != nil {
			return nil, err
		}
		if !canBusinessLineDelegateNodeAction(delegationRole, node) {
			if overriding {
				return nil, &Error{Code: "business_line_node_override_forbidden", Message: "当前成员没有此节点的业务线代办权限", Status: 403}
			}
			return nil, recordNodeOwnerRequired(node)
		}
	} else if !eligible[actor.MemberID] {
		return nil, recordNodeOwnerRequired(node)
	}
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	mutation := recordNodeMutation{
		record: before, openedFrom: len(state.Attempts),
		data: map[string]any{"nodeId": nodeID, "attempt": input.Attempt, "workflowId": before.WorkflowID},
	}
	if delegationRole != "" {
		mutation.data["businessLineId"] = before.BusinessLineID
		mutation.data["delegationRole"] = delegationRole
	}
	confirming := input.Action != "return"
	if confirming && batch && node.Conclusion != nil {
		return nil, invalid("node_conclusion_batch_unsupported", "配置了完成结论的节点须逐条确认")
	}
	if confirming {
		form := flow.Forms[node.FormID]
		if err := access.checkPinnedFieldWrites(ctx, before, form, input.Values); err != nil {
			return nil, err
		}
		if !overriding && node.Completion == "all" && !allRolesAssigned {
			return nil, recordNodeOwnerUnassigned(node)
		}
		if err := validateRecordNodeCompletionStart(ctx, access, before); err != nil {
			return nil, err
		}
		if err := mutation.confirm(ctx, access, configRevision, input, form, node,
			eligible, graph, &state, current, index); err != nil {
			return nil, err
		}
	} else {
		if delegationRole != "" {
			mutation.data["delegated"] = true
		}
		if err := mutation.returnTo(ctx, tx, actor, projectID, input, node, graph, delegationRole, &state, current, index); err != nil {
			return nil, err
		}
	}
	return &preparedRecordNodeAction{
		before: before, flow: flow, state: state, current: current, mutation: mutation, confirming: confirming,
	}, nil
}

func (prepared *preparedRecordNodeAction) apply(ctx context.Context, access recordAccess) (bool, error) {
	if err := commitRecordNodeMutation(ctx, access, prepared.before, prepared.flow, prepared.state, prepared.current, &prepared.mutation, prepared.confirming); err != nil {
		return false, err
	}
	changed, err := reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, prepared.before.ID)
	return len(changed) > 0, err
}

func (access recordAccess) previewRecordNodeBatchAction(ctx context.Context, configRevision int64, recordID, nodeID string,
	input RecordNodeActionInput, attachmentClaims map[string]string) error {
	prepared, err := access.prepareRecordNodeAction(ctx, configRevision, recordID, nodeID, input, true)
	if err != nil {
		return err
	}
	before, mutation := prepared.before, &prepared.mutation
	mutation.record.Status = prepared.state.status(prepared.flow, prepared.current)
	if _, err := checkRecordNodeMutationFinish(ctx, access, before, *mutation, prepared.confirming); err != nil {
		return err
	}
	if recordNodeMutationFinishesActivity(before, *mutation) {
		if err := access.checkRecordNodeActivityFinishCandidate(ctx, before.ID, prepared.state, prepared.current); err != nil {
			return err
		}
	}
	if err := access.checkProspectiveRecordAudience(ctx, mutation.record); err != nil {
		return err
	}
	fieldIDs := changedRecordFields(before.Values, mutation.record.Values)
	if len(fieldIDs) > 0 {
		if _, err := planRecordNodeAssigneeRefillsWithState(ctx, access, before, mutation.record, "", "", &prepared.state); err != nil {
			return err
		}
	}
	return updateRecordAttachmentClaims(ctx, access.tx, access.actor, access.projectID, mutation.record, fieldIDs, true, attachmentClaims)
}

func (access recordAccess) applyRecordNodeBatchAction(ctx context.Context, configRevision int64, recordID, nodeID string,
	input RecordNodeActionInput) error {
	prepared, err := access.prepareRecordNodeAction(ctx, configRevision, recordID, nodeID, input, true)
	if err != nil {
		return err
	}
	_, err = prepared.apply(ctx, access)
	return err
}

func (access recordAccess) checkRecordNodeActivityFinishCandidate(ctx context.Context, recordID string, state recordNodeState, current map[string]int) error {
	completed := make([]string, 0, len(current))
	for nodeID, index := range current {
		if state.Attempts[index].State == nodeCompleted {
			completed = append(completed, nodeID)
		}
	}
	// The just-completed node may itself satisfy this work item's finish gate.
	// Other work items' prerequisites still use the transaction snapshot.
	_, err := checkPlanActivityPredecessorsWithLocalNodes(ctx, access.tx, access.actor.TenantID, access.projectID,
		recordID, "", false, true, false, completed)
	return err
}

func validateRecordNodeCompletionStart(ctx context.Context, access recordAccess, before Record) error {
	_, err := checkRecordNodeCompletionStart(ctx, access, before, false)
	return err
}

func (access recordAccess) requireRecordNodeCompletionRequirements(ctx context.Context,
	record Record, node ProjectWorkflowNode, attempt int,
) error {
	if err := requireCrossSpaceFlowPrerequisites(ctx, access, record.ID, CrossSpaceFlowTarget{NodeID: node.ID}); err != nil {
		return err
	}
	if err := requirePlanDeliverablesCompleted(ctx, access.tx, access.actor.TenantID, access.projectID,
		record, node.ID, node.PlanDeliverables); err != nil {
		return err
	}
	if err := access.requireReviewIssuesClosed(ctx, record.ID, node, attempt); err != nil {
		return err
	}
	return access.requireRecordNodeWorkTime(ctx, record.ID, node, attempt)
}

func checkRecordNodeCompletionStart(ctx context.Context, access recordAccess, before Record, collectCause bool) (automationCause, error) {
	taskCause, err := checkTaskPredecessors(ctx, access.tx, access.actor.TenantID, access.projectID, before, true, false, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	activityCause, err := checkPlanActivityPredecessors(ctx, access.tx, access.actor.TenantID, access.projectID, before.ID, "",
		statusCategory(before.Workflow, before.Status) == "todo", false, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	return mergeAutomationCause(taskCause, activityCause), nil
}

// The worker already holds the project lock and has revalidated the bilateral rule.
// The exact automatic attempt still passes the normal record and dependency gates.
func (command crossSpaceNodeCompletion) complete(ctx context.Context, access recordAccess) (bool, error) {
	if !command.matches(access) {
		return false, crossSpaceSyncWriteDenied()
	}
	tx, actor, projectID, recordID := access.tx, access.actor, access.projectID, command.job.TargetRecordID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return false, err
	}
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return false, err
	}
	if before.WorkflowID != command.workflowID || before.Revision != command.recordRevision {
		return false, conflict("node_attempt_conflict", "节点已进入别的流程版本或处理轮次")
	}
	action, err := access.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return false, err
	}
	if err := action.require(ctx, access, before, action.policy.Transition, true); err != nil {
		return false, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return false, err
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == command.node.NodeID })
	if nodeIndex < 0 || flow.NodeFlow.Nodes[nodeIndex].AutoCompleteOnDeliverables || !crossSpaceFlowAutomaticNode(flow.NodeFlow.Nodes[nodeIndex]) {
		return false, conflict("node_attempt_conflict", "此节点未配置为可联动的自动节点")
	}
	current := state.currentAttempts()
	index, exists := current[command.node.NodeID]
	if !exists || state.Attempts[index].Attempt != command.node.Attempt || state.Attempts[index].ArchivedByWorkflowMigration {
		return false, conflict("node_attempt_conflict", "节点已进入别的流程版本或处理轮次")
	}
	attempt := &state.Attempts[index]
	if attempt.State == nodeCompleted {
		return false, nil
	}
	if attempt.State != nodeActive || len(attempt.Votes) != 0 {
		return false, conflict("node_not_active", "只有进行中的自动节点可由联动完成")
	}
	startCause, err := checkRecordNodeCompletionStart(ctx, access, before, true)
	if err != nil {
		return false, err
	}
	finishCause, err := checkPlanActivityPredecessors(ctx, tx, actor.TenantID, projectID, before.ID, command.node.NodeID, false, true, true)
	if err != nil {
		return false, err
	}
	spaceCause, err := checkCrossSpaceFlowPrerequisites(ctx, access, before.ID, CrossSpaceFlowTarget{NodeID: command.node.NodeID}, true)
	if err != nil {
		return false, err
	}
	proofCause, err := checkPlanDeliverablesCompleted(ctx, tx, actor.TenantID, projectID, before,
		command.node.NodeID, flow.NodeFlow.Nodes[nodeIndex].PlanDeliverables, nil, true)
	if err != nil {
		return false, err
	}
	if err := access.requireReviewIssuesClosed(ctx, before.ID, flow.NodeFlow.Nodes[nodeIndex], attempt.Attempt); err != nil {
		return false, err
	}
	activationCause, err := recordNodeActivationAutomationCause(ctx, tx, actor.TenantID, projectID, before, *attempt)
	if err != nil {
		return false, err
	}
	for _, cause := range []automationCause{startCause, finishCause, spaceCause, proofCause, activationCause} {
		actor.automationCause = mergeAutomationCause(actor.automationCause, cause)
	}
	access.actor = actor
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	mutation := recordNodeMutation{
		record: before, openedFrom: len(state.Attempts), collectAutomationCause: true, crossSpaceCompletion: &command,
	}
	now := nodeActionTime()
	attempt.finish(graph.outgoing[command.node.NodeID], before.Values, now)
	mutation.captureCompletion(attempt, false)
	if err := advanceRecordNodeStartsWithCauses(ctx, tx, actor.TenantID, projectID, before.ID, graph, &state, current, now, true); err != nil {
		return false, err
	}
	if err := commitRecordNodeMutation(ctx, access, before, flow, state, current, &mutation, true); err != nil {
		return false, err
	}
	actor = Principal{TenantID: actor.TenantID, automationCause: mutation.automationCause}
	evidence := deliverableCauseEvidence{
		collectPrerequisiteCauses: true,
		inherited:                 completedRecordCause{tx: tx, tenantID: actor.TenantID, projectID: projectID, recordID: recordID, cause: mutation.automationCause},
	}
	_, err = reconcileDeliverableNodesWithCauseEvidence(ctx, tx, actor, projectID, evidence, recordID)
	return err == nil, err
}

func commitRecordNodeMutation(ctx context.Context, access recordAccess, before Record, flow recordFlowSnapshot,
	state recordNodeState, current map[string]int, mutation *recordNodeMutation, confirming bool) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	mutation.record.Status = state.status(flow, current)
	cause, err := checkRecordNodeMutationFinish(ctx, access, before, *mutation, confirming)
	if err != nil {
		return err
	}
	actor.automationCause = mergeAutomationCause(actor.automationCause, cause)
	access.actor = actor
	wakeActor := actor
	evidence := nodeStartEvidence{collectCause: mutation.collectAutomationCause}
	if mutation.crossSpaceCompletion != nil {
		wakeActor = Principal{TenantID: actor.TenantID}
		evidence.internal = true
	}
	if err := persistRecordNodeMutation(ctx, access, before, state, mutation); err != nil {
		return err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, before.ID); err != nil {
		return err
	}
	if evidence.internal || wakeActor.canInheritAutomationCause() {
		wakeActor.automationCause = mutation.automationCause
	}
	return wakePlanNodeStartsForCompletedTask(ctx, tx, wakeActor, projectID, before, mutation.record, evidence)
}

func checkRecordNodeMutationFinish(ctx context.Context, access recordAccess, before Record, mutation recordNodeMutation,
	confirming bool) (automationCause, error) {
	if !enteredRecordDone(before, mutation.record) {
		return automationCause{}, nil
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	var predecessorCause automationCause
	if confirming {
		var err error
		predecessorCause, err = checkTaskPredecessors(ctx, tx, actor.TenantID, projectID, before, false, true, mutation.collectAutomationCause)
		if err != nil {
			return automationCause{}, err
		}
	}
	deliverableCause, err := checkTaskPlanDeliverablesCompleted(ctx, tx, actor.TenantID, projectID, before, nil, mutation.collectAutomationCause)
	return mergeAutomationCause(predecessorCause, deliverableCause), err
}

func recordNodeMutationFinishesActivity(before Record, mutation recordNodeMutation) bool {
	return mutation.completionData != nil && enteredRecordDone(before, mutation.record)
}

func normalizeRecordNodeAction(input RecordNodeActionInput) RecordNodeActionInput {
	input.Reason = strings.TrimSpace(input.Reason)
	input.Comment = strings.TrimSpace(input.Comment)
	return input
}

func validateRecordNodeAction(input RecordNodeActionInput) error {
	if input.Revision < 1 || input.Attempt < 1 {
		return invalid("invalid_node_action", "提交有效的工作项修订号和节点处理轮次")
	}
	switch input.Action {
	case "confirm":
		if input.TargetNodeID != "" || input.Reason != "" {
			return invalid("invalid_node_action", "确认节点时无需填写退回目标或原因")
		}
	case "return":
		if !configIdentifier.MatchString(input.TargetNodeID) || !configText(input.Reason, 1000) || input.Values != nil ||
			input.ConclusionID != "" || input.Comment != "" || input.OverallConclusionID != "" {
			return invalid("invalid_node_return", "退回时须选择上游节点、填写最多 1000 字的原因，并省略节点表单和完成结论")
		}
	case recordNodeOverrideAction:
		if input.TargetNodeID != "" || !configText(input.Reason, 1000) {
			return invalid("invalid_node_confirmation_override", "代为完成节点时须填写 1 至 1000 字的原因，并省略退回目标")
		}
	default:
		return invalid("invalid_node_action", "请选择确认、退回或代为完成操作")
	}
	return nil
}

func canBusinessLineDelegateNodeAction(role string, node ProjectWorkflowNode) bool {
	return role == businessLineNodeSuperAdmin || (role == businessLineNodeAdmin && !node.Restricted)
}

type recordNodeMutation struct {
	record                 Record
	event                  string
	data                   map[string]any
	eventChanges           []RecordHistoryChange
	completionData         map[string]any
	completionChanges      []RecordHistoryChange
	openedFrom             int
	collectAutomationCause bool
	automationCause        automationCause
	crossSpaceCompletion   *crossSpaceNodeCompletion
}

func (mutation *recordNodeMutation) captureCompletion(attempt *RecordNodeAttempt, overriding bool) {
	mutation.completionData = map[string]any{
		"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": mutation.record.WorkflowID,
		"selectedSuccessorIds": attempt.SelectedSuccessorIDs,
	}
	if overriding {
		mutation.completionData["confirmationOverridden"] = true
	}
	if conclusion := attempt.Conclusion; conclusion != nil {
		mutation.completionData["conclusionId"] = conclusion.OptionID
		mutation.completionData["conclusionOutcome"] = conclusion.Outcome
		mutation.completionData["conclusionSource"] = conclusion.Source
	}
}

func recordNodeConfirmation(attempt RecordNodeAttempt, memberID, completion string, eligible map[string]bool) (alreadyConfirmed, complete bool) {
	confirmed := attempt.confirmedMembers()
	alreadyConfirmed = slices.Contains(confirmed, memberID)
	confirmedCount := 0
	for _, id := range confirmed {
		if eligible[id] {
			confirmedCount++
		}
	}
	if !alreadyConfirmed {
		confirmedCount++
	}
	return alreadyConfirmed, completion == "any" || confirmedCount == len(eligible)
}

func recordNodeRoleRequired() error {
	return &Error{Code: "node_role_required", Message: "当前成员须分配到此节点的负责人角色", Status: 403}
}

func recordNodeRoleUnassigned() error {
	return conflict("node_role_unassigned", "会签节点的每个负责人角色须至少分配一名具有项目写权限的成员")
}

func recordNodeAssigneeRequired() error {
	return &Error{Code: "node_assignee_required", Message: "当前成员须分配为此节点的负责人", Status: 403}
}

func recordNodeOwnerRequired(node ProjectWorkflowNode) error {
	if effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
		return recordNodeRoleRequired()
	}
	return recordNodeAssigneeRequired()
}

func recordNodeOwnerUnassigned(node ProjectWorkflowNode) error {
	if effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked {
		return recordNodeRoleUnassigned()
	}
	return conflict("node_assignee_unassigned", "请先为会签节点分配至少一名有效负责人")
}

// checkRecordNodeConfirmation decides whether a vote completes the node, including the overall
// conclusion of a review node. Overrides skip the vote count but still choose a conclusion.
func checkRecordNodeConfirmation(attempt RecordNodeAttempt, node ProjectWorkflowNode, memberID string, eligible map[string]bool,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence recordNodeConclusionEvidence,
) (alreadyConfirmed, complete bool, conclusion *RecordNodeConclusion, err error) {
	votesComplete := true
	if !overriding {
		alreadyConfirmed, votesComplete = recordNodeConfirmation(attempt, memberID, node.Completion, eligible)
		if alreadyConfirmed && !votesComplete {
			return false, false, nil, conflict("node_already_confirmed", "当前成员已确认本轮节点")
		}
	}
	conclusion, complete, err = checkRecordNodeConclusion(node, attempt, eligible, memberID, input, alreadyConfirmed, votesComplete, overriding, now, evidence)
	if err != nil {
		return false, false, nil, err
	}
	if !complete && len(input.Values) > 0 {
		if conclusion != nil && conclusion.Blocked {
			return false, false, nil, invalid("node_values_requires_completion", "整体结论未通过，节点不会完成，请勿提交完成表单")
		}
		return false, false, nil, invalid("node_values_requires_completion", "只可在完成节点的最后一次确认中提交表单")
	}
	return alreadyConfirmed, complete, conclusion, nil
}

type recordNodeReviewOpinion struct {
	ConclusionID string `json:"conclusionId"`
	Comment      string `json:"comment,omitempty"`
}

func recordNodeReviewOpinionChange(attempt RecordNodeAttempt, memberID string, input RecordNodeActionInput) RecordHistoryChange {
	change := RecordHistoryChange{Field: nodeReviewOpinionHistoryField}
	for _, vote := range attempt.Votes {
		if vote.MemberID == memberID && vote.RevokedAt == nil && vote.ConclusionID != "" {
			change.Before, _ = json.Marshal(recordNodeReviewOpinion{ConclusionID: vote.ConclusionID, Comment: vote.Comment})
			break
		}
	}
	change.After, _ = json.Marshal(recordNodeReviewOpinion{ConclusionID: input.ConclusionID, Comment: input.Comment})
	return change
}

func (mutation *recordNodeMutation) confirm(ctx context.Context, access recordAccess, configRevision int64,
	input RecordNodeActionInput, form *RecordTransitionForm, node ProjectWorkflowNode, eligible map[string]bool,
	graph recordNodeGraph, state *recordNodeState, current map[string]int, index int) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	attempt := &state.Attempts[index]
	overriding := input.Action == recordNodeOverrideAction
	now := nodeActionTime()
	var evidence recordNodeConclusionEvidence
	if !overriding && node.Conclusion.hasElementRules() {
		if _, votesComplete := recordNodeConfirmation(*attempt, actor.MemberID, node.Completion, eligible); votesComplete {
			var err error
			evidence, err = access.loadRecordNodeConclusionEvidence(ctx, mutation.record.ID, node)
			if err != nil {
				return err
			}
		}
	}
	alreadyConfirmed, complete, conclusion, err := checkRecordNodeConfirmation(*attempt, node, actor.MemberID, eligible, input, overriding, now, evidence)
	if err != nil {
		return err
	}
	branchValues := mutation.record.Values
	if complete {
		if err := validatePlanActivityPredecessors(ctx, tx, actor.TenantID, projectID, mutation.record.ID, node.ID, false, true); err != nil {
			return err
		}
		values, historical, err := prepareRecordValues(ctx, tx, actor.TenantID, projectID, configRevision,
			actor.MemberID, mutation.record, UpdateRecordInput{TransitionValues: input.Values}, form, nil)
		if err != nil {
			return err
		}
		if err := access.requireRecordNodeCompletionRequirements(ctx, mutation.record, node, attempt.Attempt); err != nil {
			return err
		}
		mutation.record.Values = values
		mutation.completionChanges = historical
		// The pinned branch can read a historical submission that the current field no longer accepts.
		branchValues = recordTransitionBranchValues(values, historical)
	}
	if overriding {
		attempt.Conclusion = conclusion
		attempt.finish(graph.outgoing[node.ID], branchValues, now)
		mutation.event = recordNodeConfirmationOverrideEvent
		reason, _ := json.Marshal(input.Reason)
		mutation.eventChanges = []RecordHistoryChange{{Field: nodeConfirmationOverrideReasonField, After: reason}}
	} else {
		if node.Conclusion != nil {
			mutation.eventChanges = []RecordHistoryChange{recordNodeReviewOpinionChange(*attempt, actor.MemberID, input)}
		}
		attempt.confirm(actor.MemberID, alreadyConfirmed, complete, input, conclusion, graph.outgoing[node.ID], branchValues, now)
		// A review owner may revise their conclusion while a failed overall conclusion keeps the node open.
		if !alreadyConfirmed || node.Conclusion != nil {
			mutation.event = recordNodeConfirmedEvent
			mutation.data["completed"] = complete
		}
		if node.Conclusion != nil {
			mutation.data["conclusionId"] = input.ConclusionID
			if alreadyConfirmed {
				mutation.data["conclusionRevised"] = true
			}
			if conclusion != nil && conclusion.Blocked {
				mutation.data["conclusionBlocked"] = true
			}
		}
	}
	if complete {
		mutation.captureCompletion(attempt, overriding)
		return advanceRecordNodeStarts(ctx, tx, actor.TenantID, projectID, mutation.record.ID, graph, state, current, now)
	}
	return nil
}

func (mutation *recordNodeMutation) returnTo(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, input RecordNodeActionInput, node ProjectWorkflowNode,
	graph recordNodeGraph, delegationRole string, state *recordNodeState, current map[string]int, index int) error {
	if err := graph.markReturn(state, current, index, node, actor.MemberID, input); err != nil {
		return err
	}
	if !graph.delegatedReturnAllowed(*state, current, input.TargetNodeID, delegationRole) {
		return &Error{Code: "business_line_node_return_forbidden", Message: "此退回影响限制节点，须具有业务线超级管理员权限", Status: 403}
	}
	now := nodeActionTime()
	graph.invalidateReturnPath(state, current, input.TargetNodeID, now)
	mutation.event = "work_item.node_returned"
	mutation.data["targetNodeId"] = input.TargetNodeID
	mutation.data["targetAttempt"] = state.nextAttempt(input.TargetNodeID)
	reason, _ := json.Marshal(input.Reason)
	mutation.eventChanges = []RecordHistoryChange{{Field: "node_return_reason", After: reason}}
	return advanceRecordNodeStarts(ctx, tx, actor.TenantID, projectID, mutation.record.ID, graph, state, current, now)
}

func persistRecordNodeMutation(ctx context.Context, access recordAccess, before Record,
	state recordNodeState, mutation *recordNodeMutation) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	record := &mutation.record
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `UPDATE records SET status = $4, attributes = $5, revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND revision = $6 AND archived_at IS NULL RETURNING revision`,
		actor.TenantID, projectID, record.ID, record.Status, string(attributes), before.Revision).Scan(&record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return err
	}
	fieldIDs := changedRecordFields(before.Values, record.Values)
	if err := syncRecordSearchText(ctx, tx, actor.TenantID, projectID, *record, false, fieldIDs); err != nil {
		return err
	}
	if err := claimRecordAttachments(ctx, tx, actor, projectID, *record, fieldIDs); err != nil {
		return err
	}
	return persistRecordNodeLedgerAndEvents(ctx, access, before, state, mutation, fieldIDs)
}

func persistRecordNodeLedgerAndEvents(ctx context.Context, access recordAccess, before Record,
	state recordNodeState, mutation *recordNodeMutation, fieldIDs []string) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	record := &mutation.record
	if err := saveRecordNodeState(ctx, tx, actor.TenantID, projectID, record.ID, state); err != nil {
		return err
	}
	// The final node can itself be the task's prerequisite. Check against the
	// candidate ledger inside the same transaction, before emitting events.
	if recordNodeMutationFinishesActivity(before, *mutation) {
		cause, err := checkPlanActivityPredecessors(ctx, tx, actor.TenantID, projectID, record.ID, "", false, true, mutation.collectAutomationCause)
		if err != nil {
			return err
		}
		actor.automationCause = mergeAutomationCause(actor.automationCause, cause)
	}
	mutation.automationCause = actor.automationCause
	if command := mutation.crossSpaceCompletion; command != nil {
		if mutation.event != "" || len(fieldIDs) != 0 || len(mutation.completionChanges) != 0 {
			return crossSpaceSyncWriteDenied()
		}
		receipt, err := command.completionAudit(before, *record, state, *mutation)
		if err != nil {
			return err
		}
		return receipt.appendEvents(ctx, actor, state.Attempts[mutation.openedFrom:], mutation.completionData)
	}
	resource := recordResource(*record)
	if mutation.event != "" {
		if err := appendEventWithChanges(ctx, tx, actor, projectID, mutation.event, resource, mutation.data, mutation.eventChanges); err != nil {
			return err
		}
	}
	if mutation.completionData != nil {
		if err := appendEventWithChanges(ctx, tx, actor, projectID, "work_item.node_completed", resource,
			mutation.completionData, mutation.completionChanges); err != nil {
			return err
		}
	}
	if err := appendRecordNodeStarts(ctx, tx, actor, projectID, *record, state.Attempts[mutation.openedFrom:]); err != nil {
		return err
	}
	if len(fieldIDs) > 0 {
		if err := appendEventWithChanges(ctx, tx, actor, projectID, "work_item.updated", resource,
			map[string]any{"titleChanged": false, "fieldIds": fieldIDs}, recordContentChanges(before, *record, fieldIDs)); err != nil {
			return err
		}
	}
	if before.Status != record.Status {
		if err := appendEvent(ctx, tx, actor, projectID, "work_item.status_changed", resource,
			map[string]any{"previousStatus": before.Status, "status": record.Status}); err != nil {
			return err
		}
	}
	if len(fieldIDs) == 0 {
		return nil
	}
	// Use persisted fields and the new attempt states, including any just completed or skipped.
	refills, err := refillRecordNodeAssigneeDefaults(ctx, access, before, *record, "", "")
	if err != nil {
		return err
	}
	return appendRecordNodeAssigneeRefillEvents(ctx, tx, actor, projectID, *record, refills)
}
