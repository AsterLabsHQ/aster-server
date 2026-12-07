package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

// A node action's admission is independent of workflow execution readiness.
// The caller must keep the member's project write transaction through enqueue.
type recordNodeActionAdmission struct {
	tx                            *sql.Tx
	tenantID, projectID, memberID string
	input                         RecordNodeActionInput
	batch                         bool
	record                        Record
	flow                          recordFlowSnapshot
	state                         recordNodeState
	node                          ProjectWorkflowNode
	current                       map[string]int
	index                         int
	eligible                      map[string]bool
	allRolesAssigned              bool
	delegationRole                string
}

func loadNodeActionMemberAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (recordAccess, int64, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "node_attempt.act")
	if err != nil {
		return recordAccess{}, 0, err
	}
	_, revision, role, err := projectAccessWithRole(ctx, scope.Transaction(), actor, scope.ProjectID(), true)
	if err != nil {
		return recordAccess{}, 0, err
	}
	if revision == 0 {
		return recordAccess{}, 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
	access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", true
	return access, revision, nil
}

func (access recordAccess) loadRecordNodeActionAdmission(ctx context.Context, recordID, nodeID string,
	input RecordNodeActionInput, batch bool,
) (*recordNodeActionAdmission, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return nil, err
	}
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return nil, err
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
	current := state.currentAttempts()
	index, exists := current[nodeID]
	if exists && state.Attempts[index].Attempt != input.Attempt {
		return nil, conflict("node_attempt_conflict", "节点已进入别的处理轮次，请刷新后重试")
	}
	if !exists || state.Attempts[index].State != nodeActive {
		return nil, conflict("node_not_active", "只有进行中的节点可执行此操作")
	}
	return &recordNodeActionAdmission{
		tx: tx, tenantID: actor.TenantID, projectID: projectID, memberID: actor.MemberID, input: input, batch: batch,
		record: before, flow: flow, state: state, node: node, current: current, index: index,
		eligible: eligible, allRolesAssigned: allRolesAssigned, delegationRole: delegationRole,
	}, nil
}

// admitRecordNodeAction is shared by direct and notification-backed submission
// and by each item in a batch. It only validates this member's authority,
// coordinates and supplied input. Completion gates run in a separate command.
func (access recordAccess) admitRecordNodeAction(ctx context.Context, recordID, nodeID string,
	input RecordNodeActionInput, batch bool,
) (*recordNodeActionAdmission, error) {
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return nil, err
	}
	subject, err := recordAuthorizationSubject(access.actor)
	if err != nil {
		return nil, err
	}
	if subject.MemberID() == "" {
		return nil, applicationOperationForbidden()
	}
	if access.tx == nil || (!access.admin && !access.projectEditor) {
		return nil, &Error{Code: "project_read_only", Message: "当前成员没有项目写权限", Status: 403}
	}
	admitted, err := access.loadRecordNodeActionAdmission(ctx, recordID, nodeID, input, batch)
	if err != nil {
		return nil, err
	}
	if !access.admin {
		profile, err := access.nodeSubmissionProfile(ctx, admitted.record.TypeID)
		if err != nil {
			return nil, err
		}
		if profile == nodeSubmissionDirectAdministrator {
			return nil, &Error{Code: "node_intent_profile_requires_project_admin", Message: "此工作项类型需要项目直属管理员提交节点操作", Status: 403}
		}
	}
	if input.Action == "return" {
		if err := admitted.validateReturn(input.TargetNodeID); err != nil {
			return nil, err
		}
	} else {
		if batch && admitted.node.Conclusion != nil {
			return nil, invalid("node_conclusion_batch_unsupported", "配置了完成结论的节点须逐条确认")
		}
		if err := validateRecordNodeSubmissionConclusion(admitted.node, input); err != nil {
			return nil, err
		}
		form := admitted.flow.Forms[admitted.node.FormID]
		if err := access.validateRecordNodeSubmissionValues(ctx, admitted.record, form, input.Values); err != nil {
			return nil, err
		}
	}
	request, err := access.nodeSubmissionRevisionRequest(ctx, admitted.record, admitted.node, input.Attempt, admitted.flow)
	if err != nil {
		return nil, err
	}
	if err := access.requireRecordNodeRevision(ctx, admitted.record, request, input.Revision); err != nil {
		return nil, err
	}
	return admitted, nil
}

func (admitted recordNodeActionAdmission) validateReturn(target string) error {
	node := admitted.node
	if !slices.Contains(node.ReturnToNodeIDs, target) || !admitted.state.canReturn(admitted.current, node.ID, target) {
		return conflict("invalid_node_return", "只能退回到当前路径中已完成且允许退回的上游节点")
	}
	if admitted.delegationRole != "" {
		graph := compileRecordNodeGraph(*admitted.flow.NodeFlow)
		if !graph.delegatedReturnAllowed(admitted.state, admitted.current, target, admitted.delegationRole) {
			return &Error{Code: "business_line_node_return_forbidden", Message: "此退回影响限制节点，须具有业务线超级管理员权限", Status: 403}
		}
	}
	return nil
}

func nodeActionAccess(assigned bool, delegationRole string, node ProjectWorkflowNode) (bool, bool) {
	if node.Completion == automaticNodeCompletion {
		return false, false
	}
	return assigned, canBusinessLineDelegateNodeAction(delegationRole, node)
}

func validateRecordNodeSubmissionConclusion(node ProjectWorkflowNode, input RecordNodeActionInput) error {
	config := node.Conclusion
	if config == nil {
		if input.ConclusionID != "" || input.Comment != "" || input.OverallConclusionID != "" {
			return invalid("invalid_node_conclusion", "本节点未配置完成结论")
		}
		return nil
	}
	overriding := input.Action == recordNodeOverrideAction
	if overriding {
		if input.ConclusionID != "" || input.Comment != "" {
			return invalid("invalid_node_conclusion", "代为完成节点时只需选择整体结论")
		}
		if input.OverallConclusionID == "" {
			return invalid("node_overall_conclusion_required", "请选择本节点的整体结论")
		}
	} else if err := checkPersonalNodeConclusion(*config, input.ConclusionID, input.Comment); err != nil {
		return err
	}
	if input.OverallConclusionID != "" {
		if !overriding && (node.Completion == "any" || config.Overall == NodeConclusionOverallRule) {
			return invalid("invalid_node_overall_conclusion", "本节点的完成规则会确定整体结论，无需另行选择")
		}
		if _, allowed := config.Option(input.OverallConclusionID); !allowed {
			return invalid("node_overall_conclusion_required", "请选择本节点的整体结论")
		}
	}
	return nil
}

func (access recordAccess) validateRecordNodeSubmissionValues(ctx context.Context, record Record,
	form *RecordTransitionForm, values map[string]json.RawMessage,
) error {
	if len(values) == 0 {
		return nil
	}
	if form == nil {
		return invalid("unexpected_transition_values", "当前流转未配置表单")
	}
	visible, err := access.projectFieldForm(ctx, record, form)
	if err != nil {
		return err
	}
	fields := indexBy(visible.Fields, func(field Field) string { return field.ID })
	ids := slices.Sorted(maps.Keys(values))
	for _, id := range ids {
		if _, exists := fields[id]; !exists {
			if !access.admin {
				return fieldWriteForbidden()
			}
			return invalid("unknown_transition_field", "请选择该流转表单中的字段")
		}
	}
	if err := access.checkPinnedFieldWrites(ctx, record, form, values); err != nil {
		return err
	}
	for _, id := range ids {
		if err := validateRecordFieldValue(fields[id], values[id]); err != nil {
			return err
		}
	}
	return nil
}
