package workitem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	recordBatchNodeActionOperation = "batch_node_actions"
	batchNodeIntent                = "batch_node_action"
	maxNodeIntentBytes             = 1 << 18

	nodeSubmissionStandard            = "standard"
	nodeSubmissionDirectAdministrator = "direct_project_administrator"

	nodeConclusionCommentNone     = "none"
	nodeConclusionCommentRequired = "required"
	nodeConclusionOverallRule     = "rule"
	maxNodeConclusionComment      = 1000

	businessLineNodeAdmin = "admin"
)

type recordBatchNodeActionPlan struct {
	items  []RecordBatchNodeActionItem
	digest [sha256.Size]byte
}

func prepareRecordBatchNodeActions(actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchNodeActionInput) (recordBatchNodeActionPlan, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return recordBatchNodeActionPlan{}, invalid("invalid_record_batch_node_action", "须提供有效的配置修订号和 1 至 50 条工作项")
	}
	items := slices.Clone(input.Items)
	slices.SortFunc(items, func(a, b RecordBatchNodeActionItem) int { return strings.Compare(a.ID, b.ID) })
	for i := range items {
		item := &items[i]
		if !workitembiz.ValidWorkItemID(item.ID) || !workitembiz.ConfigIdentifier.MatchString(item.NodeID) || (i > 0 && item.ID == items[i-1].ID) {
			return recordBatchNodeActionPlan{}, invalid("invalid_record_batch_node_action", "须提供有效的工作项和节点标识，每个工作项只可提交一次")
		}
		if item.Action != "confirm" && item.Action != "return" {
			return recordBatchNodeActionPlan{}, invalid("invalid_record_batch_node_action", "批量节点操作只支持确认或退回")
		}
		item.Reason = strings.TrimSpace(item.Reason)
		if item.Action == "confirm" && len(item.Values) == 0 {
			item.Values = nil
		}
		if err := validateRecordNodeAction(item.RecordNodeActionInput); err != nil {
			return recordBatchNodeActionPlan{}, err
		}
		if len(item.Values) > 80 {
			return recordBatchNodeActionPlan{}, invalid("invalid_fields", "每条工作项的节点表单最多可提交 80 个字段")
		}
		for id := range item.Values {
			if !workitembiz.ConfigIdentifier.MatchString(id) {
				return recordBatchNodeActionPlan{}, invalid("invalid_fields", "字段标识无效")
			}
		}
	}
	payload, err := json.Marshal(struct {
		Operation, TenantID, ProjectID, MemberID string
		ConfigRevision                           int64
		Items                                    []RecordBatchNodeActionItem
	}{recordBatchNodeActionOperation, actor.TenantID(), projectID, actor.MemberID(), input.ExpectedConfigRevision, items})
	if err != nil {
		return recordBatchNodeActionPlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchNodeActionPlan{items: items, digest: sha256.Sum256(payload)}, nil
}

// PreviewRecordNodeIntentBatch dry-runs a batch node confirm or return.
func (s *Service) PreviewRecordNodeIntentBatch(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchNodeActionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return workitembiz.RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	var result workitembiz.RecordBatchUpdatePreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		access := newRecordAccess(tx, actor, projectID)
		access.admin, access.projectEditor = role == "admin", role == "editor"
		access.projectDefinitions = make(recordProjectDefinitions)
		if _, err := access.readNodeIntentMemberFence(ctx, false); err != nil {
			return err
		}
		result = workitembiz.RecordBatchUpdatePreview{ConfigRevision: revision, CanApply: true,
			Items: make([]RecordBatchUpdatePreviewItem, 0, len(plan.items))}
		claims := make(map[string]string)
		for _, row := range plan.items {
			item := RecordBatchUpdatePreviewItem{ID: row.ID, Allowed: true}
			admitted, err := access.admitRecordNodeAction(ctx, revision, row.ID, row.NodeID, row.RecordNodeActionInput, true)
			if err == nil {
				_, err = access.nodeIntentAttachments(ctx, admitted, claims)
			}
			if err != nil {
				var problem *errs.Error
				if !errors.As(err, &problem) || problem.Status >= 500 {
					return err
				}
				result.CanApply = false
				item.Allowed, item.Code, item.Message = false, problem.Code, problem.Message
			}
			result.Items = append(result.Items, item)
		}
		if result.CanApply {
			result.PreviewHash = hex.EncodeToString(plan.digest[:])
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	return result, nil
}

// EnqueueRecordNodeIntentBatch queues a previewed batch node intent.
func (s *Service) EnqueueRecordNodeIntentBatch(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchNodeActionInput) (workitembiz.RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return workitembiz.RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	if input.PreviewHash != hex.EncodeToString(plan.digest[:]) {
		return workitembiz.RecordNodeIntentReceipt{}, conflict("invalid_record_batch_preview", "批量节点操作内容或修订号已变化，请重新预检")
	}
	return s.enqueueRecordNodeIntentBatch(ctx, actor, projectID, input.IdempotencyKey, input.ExpectedConfigRevision, plan.items)
}

func (s *Service) enqueueRecordNodeIntentBatch(ctx context.Context, actor workitembiz.Actor, projectID, idempotencyKey string, expectedRevision int64, items []RecordBatchNodeActionItem) (workitembiz.RecordNodeIntentReceipt, error) {
	if !workitembiz.ConfigIdentifier.MatchString(idempotencyKey) {
		return workitembiz.RecordNodeIntentReceipt{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	raw, err := json.Marshal(struct {
		Operation        string
		NotificationID   string
		ExpectedRevision int64
		Items            []RecordBatchNodeActionItem
	}{batchNodeIntent, "", expectedRevision, items})
	if err != nil || len(raw) > maxNodeIntentBytes {
		return workitembiz.RecordNodeIntentReceipt{}, invalid("invalid_fields", "节点提交内容无效或超过大小限制")
	}
	digest := sha256.Sum256(raw)

	var receipt workitembiz.RecordNodeIntentReceipt
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeNodeIntentWrite(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		memberFence, err := access.nodeIntentMemberFence(ctx)
		if err != nil {
			return err
		}
		replayed, found, err := access.replayNodeIntent(ctx, batchNodeIntent, idempotencyKey, items, digest)
		if err != nil {
			return err
		}
		if found {
			receipt = replayed
			return nil
		}
		if revision != expectedRevision {
			return staleRecordBatchConfig()
		}

		var expires sql.NullTime
		claims := make(map[string]string)
		type storedItem struct {
			RecordID string          `json:"record_id"`
			NodeID   string          `json:"node_id"`
			Attempt  int             `json:"attempt"`
			Fence    string          `json:"fence"`
			Input    json.RawMessage `json:"input"`
		}
		stored := make([]storedItem, 0, len(items))
		for _, item := range items {
			admitted, err := access.admitRecordNodeAction(ctx, revision, item.ID, item.NodeID, item.RecordNodeActionInput, true)
			if err != nil {
				return err
			}
			fence, err := access.nodeIntentItemFence(ctx, admitted)
			if err != nil {
				return err
			}
			attachmentExpiry, err := access.nodeIntentAttachments(ctx, admitted, claims)
			if err != nil {
				return err
			}
			if attachmentExpiry.Valid && (!expires.Valid || attachmentExpiry.Time.Before(expires.Time)) {
				expires = attachmentExpiry
			}
			payload, err := encodeNodeIntentItem(admitted.input)
			if err != nil {
				return err
			}
			stored = append(stored, storedItem{item.ID, item.NodeID, item.Attempt, hex.EncodeToString(fence[:]), payload})
		}
		id, err := newSystemID()
		if err != nil {
			return err
		}
		payload, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		writer := recordNodeIntentWriter{}
		receipt.ID = id
		receipt.AcceptedAt, receipt.ExpiresAt, err = writer.InsertNodeIntentTx(ctx, tx, workitemtx.NodeIntentRow{
			TenantID: actor.TenantID(), ProjectID: projectID, ID: id, ActorMemberID: actor.MemberID(),
			Operation: batchNodeIntent, IdempotencyKey: idempotencyKey, RequestDigest: digest[:],
			ProjectConfigRevision: revision, MemberFence: memberFence[:], ItemCount: len(stored), ExpiresAt: expires,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return invalidAttachmentReference()
		}
		if err != nil {
			return err
		}
		return writer.InsertNodeIntentItemsTx(ctx, tx, actor.TenantID(), projectID, id, payload)
	})
	if err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, err
	}
	return receipt, nil
}

func (access recordAccess) replayNodeIntent(ctx context.Context, operation, idempotencyKey string,
	items []RecordBatchNodeActionItem, digest [sha256.Size]byte,
) (workitembiz.RecordNodeIntentReceipt, bool, error) {
	var receipt workitembiz.RecordNodeIntentReceipt
	var prior []byte
	var expiresAt sql.NullTime
	err := access.tx.QueryRowContext(ctx, `SELECT id::text,accepted_at,NULLIF(expires_at,'infinity'::timestamptz),request_digest
        FROM record_node_intents
        WHERE (tenant_id,project_id,actor_member_id,operation,idempotency_key)=($1,$2,$3,$4,$5)`,
		access.actor.TenantID(), access.projectID, access.actor.MemberID(), operation, idempotencyKey).
		Scan(&receipt.ID, &receipt.AcceptedAt, &expiresAt, &prior)
	receipt.ExpiresAt = expiresAt.Time
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordNodeIntentReceipt{}, false, nil
	}
	if err != nil {
		return workitembiz.RecordNodeIntentReceipt{}, false, err
	}
	if !bytes.Equal(prior, digest[:]) {
		return workitembiz.RecordNodeIntentReceipt{}, false, conflict("idempotency_key_conflict", "此幂等键已用于其他节点提交")
	}
	for _, item := range items {
		if err := access.requireVisible(ctx, item.ID); err != nil {
			return workitembiz.RecordNodeIntentReceipt{}, false, err
		}
	}
	return receipt, true, nil
}

func recordAuthorizationSubject(actor workitembiz.Actor) (authz.Subject, error) {
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return authz.Subject{}, invalidApplicationToken()
		}
		return authz.Subject{}, missing("project_not_found", "项目不存在或无法访问")
	}
	return actor.Subject, nil
}

func authorizeNodeIntentWrite(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (recordAccess, int64, error) {
	if _, err := recordAuthorizationSubject(actor); err != nil {
		return recordAccess{}, 0, err
	}
	if actor.IsApplication() {
		return recordAccess{}, 0, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return recordAccess{}, 0, err
	}
	return loadNodeActionMemberAccess(ctx, tx, actor, projectID)
}

func loadNodeActionMemberAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (recordAccess, int64, error) {
	return lockNodeActionMemberAccess(ctx, tx, actor, projectID, false)
}

func lockNodeActionMemberAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, shared bool) (recordAccess, int64, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "node_attempt.act")
	if err != nil {
		return recordAccess{}, 0, err
	}
	var revision int64
	var role string
	if shared {
		revision, role, err = authzread.ShareProjectRoleAccess(ctx, scope.Transaction(), actor.Subject, scope.ProjectID())
		if err == nil && role == "viewer" {
			err = forbidden("project_read_only", "当前成员没有项目写权限")
		}
	} else {
		revision, role, err = projectAccessWithRole(ctx, scope.Transaction(), actor, scope.ProjectID(), true)
	}
	if err != nil {
		return recordAccess{}, 0, err
	}
	if revision == 0 {
		return recordAccess{}, 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
	access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", true
	access.projectDefinitions = make(recordProjectDefinitions)
	return access, revision, nil
}

type recordNodeActionAdmission struct {
	tx                            *sql.Tx
	tenantID, projectID, memberID string
	input                         workitembiz.RecordNodeActionInput
	batch                         bool
	record                        workitembiz.Record
	flow                          recordFlowSnapshot
	state                         recordNodeState
	node                          configmodel.ProjectWorkflowNode
	current                       map[string]int
	index                         int
	eligible                      map[string]bool
	allRolesAssigned              bool
	delegationRole                string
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
	return checkedNodeState(recordID, *flow, state)
}

func checkedNodeState(recordID string, flow recordFlowSnapshot, state recordNodeState) (recordFlowSnapshot, recordNodeState, error) {
	if len(state.Attempts) != 0 && !slices.ContainsFunc(state.Attempts, func(attempt configmodel.RecordNodeAttempt) bool { return attempt.NodeID == flow.NodeFlow.StartNodeID }) {
		return recordFlowSnapshot{}, recordNodeState{}, fmt.Errorf("node workflow for work item %q has no start attempt history", recordID)
	}
	return flow, state, nil
}

func (access recordAccess) actionNodeFlow(ctx context.Context, recordID string) (recordFlowSnapshot, recordNodeState, error) {
	if read := access.actionRead; read != nil {
		state := read.nodes[recordID].state
		state.Attempts = slices.Clone(state.Attempts)
		return checkedNodeState(recordID, read.flows[recordID], state)
	}
	return loadRequiredRecordNodeFlow(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
}

func (access recordAccess) loadRecordNodeActionAdmission(ctx context.Context, recordID, nodeID string,
	input workitembiz.RecordNodeActionInput, batch bool,
) (*recordNodeActionAdmission, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if err := access.requireVisible(ctx, recordID); err != nil {
		return nil, err
	}
	before, err := access.fullRecord(ctx, recordID)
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
	if err := requireRecordMutable(before); err != nil {
		return nil, err
	}
	flow, state, err := access.actionNodeFlow(ctx, recordID)
	if err != nil {
		return nil, err
	}
	nodeIndex := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == nodeID })
	if nodeIndex < 0 {
		return nil, missing("node_not_found", "节点不存在")
	}
	node := flow.NodeFlow.Nodes[nodeIndex]
	if node.Completion == automaticNodeCompletion {
		if node.AutoCompleteOnDeliverables {
			return nil, forbidden("node_automatic_completion_required", "系统会在所需交付物和前置条件全部满足后完成节点")
		}
		return nil, forbidden("node_automatic_completion_required", "自动节点由已授权的联动任务完成")
	}
	overriding := input.Action == recordNodeOverrideAction
	var eligible map[string]bool
	var allRolesAssigned bool
	if !overriding && access.actionRead != nil {
		facts := access.actionRead.nodes[recordID]
		editors := facts.editors
		if node.AssigneeMode != nodeAssigneeModeRoleLinked {
			editors = facts.assignable
		}
		eligible = workitemmodel.RecordNodeAssigneesFromEditors(before.RoleAssignments, node, facts.assignments[node.ID], editors)
		allRolesAssigned = workitemmodel.RecordNodeAssigneesReady(node, before.RoleAssignments, eligible)
	} else if !overriding {
		var explicit []string
		if node.AssigneeMode != nodeAssigneeModeRoleLinked {
			sets, err := loadRecordNodeAssigneeSets(ctx, tx, actor.TenantID(), projectID, recordID)
			if err != nil {
				return nil, err
			}
			explicit = sets[nodeID]
		}
		eligible, allRolesAssigned, err = resolveRecordNodeAssigneesWithReady(ctx, tx, actor.TenantID(), projectID, recordID, before.RoleAssignments, node, explicit)
		if err != nil {
			return nil, err
		}
	}
	var delegationRole string
	if overriding || (input.Action == "return" && !eligible[actor.MemberID()]) {
		delegationRole, err = resolveBusinessLineNodeGrant(ctx, access, before)
		if err != nil {
			return nil, err
		}
		if !canBusinessLineDelegateNodeAction(delegationRole, node) {
			if overriding {
				return nil, forbidden("business_line_node_override_forbidden", "当前成员没有此节点的业务线代办权限")
			}
			return nil, recordNodeOwnerRequired(node)
		}
	} else if !eligible[actor.MemberID()] {
		return nil, recordNodeOwnerRequired(node)
	}
	current := state.CurrentAttempts()
	index, exists := current[nodeID]
	if exists && state.Attempts[index].Attempt != input.Attempt {
		return nil, conflict("node_attempt_conflict", "节点已进入别的处理轮次，请刷新后重试")
	}
	if !exists || !workitemmodel.ActiveManualRecordNode(state.Attempts[index], node.Completion) {
		return nil, conflict("node_not_active", "只有进行中的节点可执行此操作")
	}
	return &recordNodeActionAdmission{
		tx: tx, tenantID: actor.TenantID(), projectID: projectID, memberID: actor.MemberID(), input: input, batch: batch,
		record: before, flow: flow, state: state, node: node, current: current, index: index,
		eligible: eligible, allRolesAssigned: allRolesAssigned, delegationRole: delegationRole,
	}, nil
}

func (access recordAccess) admitRecordNodeAction(ctx context.Context, revision int64, recordID, nodeID string,
	input workitembiz.RecordNodeActionInput, batch bool,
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
		return nil, forbidden("project_read_only", "当前成员没有项目写权限")
	}
	admitted, err := access.loadRecordNodeActionAdmission(ctx, recordID, nodeID, input, batch)
	if err != nil {
		return nil, err
	}
	if err := access.requireNodeSubmissionProfile(ctx, admitted.record.TypeID); err != nil {
		return nil, err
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
		if err := access.validateRecordNodeSubmissionValues(ctx, revision, admitted.record, form, input.Values); err != nil {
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
	if !slices.Contains(node.ReturnToNodeIDs, target) || !admitted.state.CanReturn(admitted.current, node.ID, target) {
		return conflict("invalid_node_return", "只能退回到当前路径中已完成且允许退回的上游节点")
	}
	if admitted.delegationRole != "" {
		graph := compileRecordNodeGraph(*admitted.flow.NodeFlow)
		if !graph.DelegatedReturnAllowed(admitted.state, admitted.current, target, admitted.delegationRole) {
			return forbidden("business_line_node_return_forbidden", "此退回影响限制节点，须具有业务线超级管理员权限")
		}
	}
	return nil
}

func canBusinessLineDelegateNodeAction(role string, node configmodel.ProjectWorkflowNode) bool {
	return role == businessLineNodeSuperAdmin || (role == businessLineNodeAdmin && !node.Restricted)
}

func recordNodeOwnerRequired(node configmodel.ProjectWorkflowNode) error {
	if node.AssigneeMode == nodeAssigneeModeRoleLinked {
		return forbidden("node_role_required", "当前成员须分配到此节点的负责人角色")
	}
	return forbidden("node_assignee_required", "当前成员须分配为此节点的负责人")
}

func normalizeRecordNodeAction(input workitembiz.RecordNodeActionInput) workitembiz.RecordNodeActionInput {
	input.Reason = strings.TrimSpace(input.Reason)
	input.Comment = strings.TrimSpace(input.Comment)
	return input
}

func validateRecordNodeAction(input workitembiz.RecordNodeActionInput) error {
	if !input.Revision.Valid() {
		return invalid("invalid_node_action", "提交有效的节点修订号和处理轮次")
	}
	if input.Attempt < 1 {
		return invalid("invalid_node_action", "提交有效的节点处理轮次")
	}
	switch input.Action {
	case "confirm":
		if input.TargetNodeID != "" || input.Reason != "" {
			return invalid("invalid_node_action", "确认节点时无需填写退回目标或原因")
		}
	case "return":
		if !workitembiz.ConfigIdentifier.MatchString(input.TargetNodeID) || !configText(input.Reason, 1000) || input.Values != nil ||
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

func validNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= maxNodeConclusionComment
}

func checkPersonalNodeConclusion(conclusion configmodel.ProjectNodeConclusion, optionID, comment string) error {
	if _, ok := conclusion.Option(optionID); !ok {
		return invalid("node_conclusion_required", "请选择本节点的个人完成结论")
	}
	switch {
	case !validNodeConclusionComment(comment):
		return invalid("invalid_node_conclusion_comment", "完成意见最多 1000 字")
	case conclusion.Comment == nodeConclusionCommentNone && comment != "":
		return invalid("invalid_node_conclusion_comment", "本节点不填写完成意见")
	case conclusion.Comment == nodeConclusionCommentRequired && comment == "":
		return invalid("node_conclusion_comment_required", "请填写完成意见")
	}
	return nil
}

func validateRecordNodeSubmissionConclusion(node configmodel.ProjectWorkflowNode, input workitembiz.RecordNodeActionInput) error {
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
		if !overriding && (node.Completion == "any" || config.Overall == nodeConclusionOverallRule) {
			return invalid("invalid_node_overall_conclusion", "本节点的完成规则会确定整体结论，无需另行选择")
		}
		if _, allowed := config.Option(input.OverallConclusionID); !allowed {
			return invalid("node_overall_conclusion_required", "请选择本节点的整体结论")
		}
	}
	return nil
}

func (access recordAccess) validateRecordNodeSubmissionValues(ctx context.Context, revision int64, record workitembiz.Record,
	form *configmodel.RecordTransitionForm, values map[string]json.RawMessage,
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
	fields := indexBy(visible.Fields, func(field configmodel.Field) string { return field.ID })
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
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return err
	}
	currentFields := projectTypeFields(definition, kind)
	if hasDetailFieldConditions(definition, kind.ID) {
		formID, err := readFullRecordDetailFormID(ctx, access.tx, access.actor.TenantID(), access.projectID, kind, access.memberID(), record)
		if err != nil {
			return err
		}
		detail := definitionRecordForm(definition, formID)
		merged := workitemmodel.RecordFormEditValues(currentFields, form, record.Values, nil, values)
		if err := workitemmodel.ValidateRecordFormWrites(detail, record.Values, merged, values); err != nil {
			return access.describeFieldError(ctx, record, form, err)
		}
		for id := range workitemmodel.HiddenRecordFormFields(detail, merged) {
			if field, ok := fields[id]; ok {
				field.Required = false
				fields[id] = field
			}
		}
	}
	for _, id := range ids {
		field := fields[id]
		current, bound := currentFields[id]
		var previous json.RawMessage
		if bound && current.Kind == field.Kind {
			previous = projectPinnedCompoundValue(field, current, record.Values[id])
		}
		if err := validateRecordFieldValueChange(field, previous, values[id]); err != nil {
			return atFields(err, id)
		}
		if bound && current.Kind == field.Kind {
			if err := workitemmodel.ValidateFieldValueOptionAvailability(current, record.Values[id], values[id]); err != nil {
				return atFields(err, id)
			}
		}
	}
	return nil
}

func (access recordAccess) nodeIntentMemberFence(ctx context.Context) ([sha256.Size]byte, error) {
	return access.readNodeIntentMemberFence(ctx, true)
}

func (access recordAccess) readNodeIntentMemberFence(ctx context.Context, lock bool) ([sha256.Size]byte, error) {
	if lock {
		var spaceID string
		err := access.tx.QueryRowContext(ctx, `SELECT s.id FROM spaces s JOIN projects p
            ON (p.tenant_id,p.space_id)=(s.tenant_id,s.id)
            WHERE (p.tenant_id,p.id)=($1,$2) FOR SHARE OF s`, access.actor.TenantID(), access.projectID).Scan(&spaceID)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	const memberFenceBaseSQL = `SELECT jsonb_build_array(
            member.node_intent_grant_stamp, account.node_intent_grant_stamp, grant_entry.node_intent_grant_stamp,
            project.lifecycle_revision, space.lifecycle_revision,
            (SELECT direct.node_intent_grant_stamp FROM space_members direct
               WHERE (direct.tenant_id,direct.space_id,direct.member_id)=(space.tenant_id,space.id,member.id)),
            (SELECT revision FROM space_department_grant_revisions departments
               WHERE (departments.tenant_id,departments.space_id)=(space.tenant_id,space.id)),
            COALESCE((SELECT revision FROM tenant_organization_directories WHERE tenant_id=member.tenant_id),0))
        FROM tenant_members member
        JOIN users account ON account.id=member.user_id
        JOIN project_members grant_entry ON (grant_entry.tenant_id,grant_entry.member_id)=(member.tenant_id,member.id)
        JOIN projects project ON (project.tenant_id,project.id)=(grant_entry.tenant_id,grant_entry.project_id)
        JOIN spaces space ON (space.tenant_id,space.id)=(project.tenant_id,project.space_id)
        WHERE (member.tenant_id,grant_entry.project_id,member.id)=($1,$2,$3)
            AND member.kind='human' AND member.disabled_at IS NULL AND member.left_at IS NULL AND account.status='active'
            AND grant_entry.role IN ('admin','editor') AND project.deleted_at IS NULL AND space.deleted_at IS NULL`
	var facts []byte
	var err error
	if lock {
		err = access.tx.QueryRowContext(ctx, memberFenceBaseSQL+` FOR SHARE OF member,account`,
			access.actor.TenantID(), access.projectID, access.actor.MemberID()).Scan(&facts)
	} else {
		err = access.tx.QueryRowContext(ctx, memberFenceBaseSQL,
			access.actor.TenantID(), access.projectID, access.actor.MemberID()).Scan(&facts)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return [sha256.Size]byte{}, missing("project_not_found", "项目不存在或无法访问")
	}
	return sha256.Sum256(facts), err
}

func (access recordAccess) nodeIntentItemFence(ctx context.Context, admitted *recordNodeActionAdmission) ([sha256.Size]byte, error) {
	var groups []string
	if !access.admin {
		var err error
		groups, err = access.nodeIntentPolicyGroups(ctx, admitted)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	if groups == nil {
		groups = []string{}
	}
	var facts []byte
	err := access.tx.QueryRowContext(ctx, `SELECT jsonb_build_array(r.type_id,r.flow_config_revision,r.flow_key,r.node_lifecycle_stamp,r.node_intent_grant_stamp,
            attempt.position,
            (SELECT jsonb_agg(jsonb_build_array(clock.field_id,clock.generation) ORDER BY clock.field_id COLLATE "C")
               FROM record_field_clocks clock WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(r.tenant_id,r.project_id,r.id)
                 AND clock.field_id IN (SELECT condition->>'fieldId'
                    FROM jsonb_array_elements(kind.visibility_rules) rules(rule)
                    CROSS JOIN LATERAL jsonb_array_elements(rules.rule->'conditions') conditions(condition))),
            (SELECT m.id FROM record_workflow_migrations m WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)
               ORDER BY m.record_revision DESC LIMIT 1),
            (SELECT jsonb_agg(jsonb_build_array(clock.role_id,clock.generation) ORDER BY clock.role_id COLLATE "C")
               FROM record_assignment_clocks clock WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(r.tenant_id,r.project_id,r.id)),
            (SELECT roster.stamp FROM record_node_roster_stamps roster
               WHERE (roster.tenant_id,roster.project_id,roster.record_id,roster.flow_config_revision,roster.flow_key,roster.node_id,roster.member_id)
                 =(r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,$4,$6)),
            CASE WHEN $7::boolean THEN (SELECT revision FROM space_business_line_directories directory
               WHERE (directory.tenant_id,directory.space_id)=(r.tenant_id,r.business_line_space_id)) END,
            CASE WHEN $7::boolean THEN (
                WITH RECURSIVE lineage(id,parent_id,depth) AS (
                    SELECT line.id,line.parent_id,1 FROM space_business_lines line
                    WHERE (line.tenant_id,line.space_id,line.id)=(r.tenant_id,r.business_line_space_id,r.business_line_id)
                    UNION ALL
                    SELECT line.id,line.parent_id,lineage.depth+1 FROM lineage
                    JOIN space_business_lines line
                        ON (line.tenant_id,line.space_id,line.id)=(r.tenant_id,r.business_line_space_id,lineage.parent_id)
                    WHERE lineage.depth < $9)
                SELECT jsonb_agg(jsonb_build_array(lineage.id,grant_revision.revision) ORDER BY lineage.depth)
                FROM lineage LEFT JOIN space_business_line_node_grant_revisions grant_revision
                    ON (grant_revision.tenant_id,grant_revision.space_id,grant_revision.business_line_id)
                       =(r.tenant_id,r.business_line_space_id,lineage.id)) END,
            (SELECT jsonb_agg(jsonb_build_array(chosen.id,g.revision,g.active) ORDER BY chosen.id COLLATE "C")
               FROM unnest($8::text[]) chosen(id)
               LEFT JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(r.tenant_id,chosen.id)))
        FROM records r
        JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
        JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)
            =(r.tenant_id,r.project_id,r.id,$4,$5)
        WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NULL AND r.archived_at IS NULL
            AND attempt.snapshot->>'state'='active'`,
		access.actor.TenantID(), access.projectID, admitted.record.ID, admitted.node.ID, admitted.input.Attempt,
		access.actor.MemberID(), admitted.delegationRole != "", groups, definitionmodel.MaxBusinessLineDepth).Scan(&facts)
	if errors.Is(err, sql.ErrNoRows) {
		return [sha256.Size]byte{}, conflict("node_not_active", "只有进行中的节点可执行此操作")
	}
	return sha256.Sum256(facts), err
}

func (access recordAccess) requireNodeSubmissionProfile(ctx context.Context, typeID string) error {
	if access.admin {
		return nil
	}
	profile, err := access.nodeSubmissionProfile(ctx, typeID)
	if err == nil && profile == nodeSubmissionDirectAdministrator {
		err = forbidden("node_intent_profile_requires_project_admin", "此工作项类型需要项目直属管理员提交节点操作")
	}
	return err
}

func (access recordAccess) nodeSubmissionProfile(ctx context.Context, typeID string) (string, error) {
	if access.actionRead != nil {
		if access.actionRead.adminTypes[typeID] {
			return nodeSubmissionDirectAdministrator, nil
		}
		return nodeSubmissionStandard, nil
	}
	var hasExternalAuthority bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
            SELECT 1 FROM entity_types kind
            WHERE (kind.tenant_id,kind.project_id,kind.id)=($1,$2,$3)
                AND `+workitemtx.NodeRequiresAdministratorSQL+`)`,
		access.actor.TenantID(), access.projectID, typeID).Scan(&hasExternalAuthority)
	if err != nil {
		return "", err
	}
	if hasExternalAuthority {
		return nodeSubmissionDirectAdministrator, nil
	}
	return nodeSubmissionStandard, nil
}

func (access recordAccess) nodeIntentPolicyGroups(ctx context.Context, admitted *recordNodeActionAdmission) ([]string, error) {
	rows, err := access.tx.QueryContext(ctx, `WITH kind AS MATERIALIZED (
            SELECT read_group_ids,visibility_rules,action_policy FROM entity_types
            WHERE (tenant_id,project_id,id)=($1,$2,$3)
        )
        SELECT unnest(read_group_ids) FROM kind
        UNION
        SELECT grants.id FROM kind
            CROSS JOIN LATERAL jsonb_array_elements(visibility_rules) rules(rule)
            CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(rules.rule->'groupIds','[]'::jsonb)) grants(id)
        UNION
        SELECT grants.id FROM kind
            CROSS JOIN LATERAL jsonb_each(action_policy) rules(name,rule)
            CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(rules.rule->'groupIds','[]'::jsonb)) grants(id)
            WHERE rules.name IN ('transition','batchUpdate')`, access.actor.TenantID(), access.projectID, admitted.record.TypeID)
	groups, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	form := admitted.flow.Forms[admitted.node.FormID]
	if form != nil && len(admitted.input.Values) != 0 {
		policies, err := access.fieldPolicies(ctx, admitted.record.TypeID)
		if err != nil {
			return nil, err
		}
		for _, field := range form.Fields {
			if _, supplied := admitted.input.Values[field.ID]; !supplied {
				continue
			}
			current := policies[field.ID]
			groups = append(groups, current.read.groups...)
			groups = append(groups, current.write.groups...)
			groups = append(groups, field.ReadGroupIDs...)
			groups = append(groups, field.WriteGroupIDs...)
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups), nil
}

func (access recordAccess) nodeIntentAttachments(ctx context.Context, admitted *recordNodeActionAdmission,
	reserved map[string]string,
) (sql.NullTime, error) {
	var expiry sql.NullTime
	form := admitted.flow.Forms[admitted.node.FormID]
	if form == nil || len(admitted.input.Values) == 0 {
		return expiry, nil
	}
	for _, field := range form.Fields {
		value := admitted.input.Values[field.ID]
		if field.Kind != attachmentFieldKind || value == nil || recordValueCleared(value) {
			continue
		}
		ids, err := parseAttachmentFieldIDs(value)
		if err != nil {
			return sql.NullTime{}, err
		}
		slot := admitted.record.ID + "\x00" + field.ID
		for _, id := range ids {
			if prior := reserved[id]; prior != "" && prior != slot {
				return sql.NullTime{}, invalidAttachmentReference()
			}
			reserved[id] = slot
		}
		fieldExpiry, err := previewRecordAttachments(ctx, access.tx, access.actor, access.projectID, admitted.record.ID, field.ID, ids)
		if err != nil {
			return sql.NullTime{}, err
		}
		if fieldExpiry.Valid && (!expiry.Valid || fieldExpiry.Time.Before(expiry.Time)) {
			expiry = fieldExpiry
		}
	}
	return expiry, nil
}

func encodeNodeIntentItem(input workitembiz.RecordNodeActionInput) ([]byte, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return raw, nil
}

type recordNodeRevisionPurpose string

const recordNodeSubmitRevision recordNodeRevisionPurpose = "submit"

type recordNodeRevisionKey struct {
	NodeID  string                    `json:"node_id"`
	Attempt int                       `json:"attempt"`
	Purpose recordNodeRevisionPurpose `json:"purpose"`
	RoleID  string                    `json:"role_id"`
}

type recordNodeRevisionRequest struct {
	recordNodeRevisionKey
	FieldIDs  []string `json:"field_ids"`
	MemberIDs []string `json:"member_ids"`
}

func (access recordAccess) nodeSubmissionRevisionRequest(ctx context.Context, record workitembiz.Record, node configmodel.ProjectWorkflowNode,
	attempt int, flow recordFlowSnapshot,
) (recordNodeRevisionRequest, error) {
	request := recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: node.ID, Attempt: attempt, Purpose: recordNodeSubmitRevision,
	}}
	form, err := access.projectFieldForm(ctx, record, flow.Forms[node.FormID])
	if err != nil || form == nil || len(form.Fields) == 0 {
		return request, err
	}
	policies, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return request, err
	}
	for _, field := range form.Fields {
		current, exists := policies[field.ID]
		if !exists || field.Kind == formulaFieldKind {
			continue
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, record, current, false)
		if err != nil {
			return request, err
		}
		if !allowed {
			continue
		}
		allowed, err = access.allowsRecordFieldWrite(ctx, record, fieldDefinitionAccess(field), false)
		if err != nil {
			return request, err
		}
		if allowed {
			request.FieldIDs = append(request.FieldIDs, field.ID)
		}
	}
	request.FieldIDs = normalizeRecordNodeRevisionIDs(request.FieldIDs)
	return request, nil
}

type recordNodeRevisionFacts struct {
	recordNodeRevisionKey
	typeID, workflow, migration, lifecycle, phase, action, ownOpinion, reviewStamp string
	configRevision, roleGeneration                                                 int64
	fields, roster                                                                 json.RawMessage
}

func (facts recordNodeRevisionFacts) revision(tenantID, projectID, recordID, memberID string) (RecordNodeRevision, error) {
	payload, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, TypeID, Workflow, Migration, Lifecycle, Phase, Action, OwnOpinion string
		ReviewStamp                                                                                                        string `json:",omitempty"`
		Key                                                                                                                recordNodeRevisionKey
		ConfigRevision, RoleGeneration                                                                                     int64
		Fields, Roster                                                                                                     json.RawMessage
	}{
		Domain: "work-item-node-mutation-v1", TenantID: tenantID, ProjectID: projectID, RecordID: recordID, MemberID: memberID,
		TypeID: facts.typeID, Workflow: facts.workflow, Migration: facts.migration, Lifecycle: facts.lifecycle, Phase: facts.phase,
		Action: facts.action, OwnOpinion: facts.ownOpinion, ReviewStamp: facts.reviewStamp, Key: facts.recordNodeRevisionKey,
		ConfigRevision: facts.configRevision, RoleGeneration: facts.roleGeneration, Fields: facts.fields, Roster: facts.roster,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return RecordNodeRevision(hex.EncodeToString(digest[:])), nil
}

type scopedNodeRevision struct {
	recordNodeRevisionRequest
	RecordID string `json:"record_id"`
	TypeID   string `json:"type_id"`
	FlowKey  string `json:"flow_key"`
}

func nodeRevisionScope(record workitembiz.Record, request recordNodeRevisionRequest) scopedNodeRevision {
	return scopedNodeRevision{request, record.ID, record.TypeID, record.WorkflowID}
}

func (access recordAccess) loadRecordNodeRevisions(ctx context.Context, record workitembiz.Record, requests []recordNodeRevisionRequest) (map[recordNodeRevisionKey]RecordNodeRevision, error) {
	scoped := make([]scopedNodeRevision, len(requests))
	for i, request := range requests {
		scoped[i] = nodeRevisionScope(record, request)
	}
	revisions, err := access.readNodeRevisions(ctx, scoped)
	return revisions[record.ID], err
}

func (access recordAccess) readNodeRevisions(ctx context.Context, requests []scopedNodeRevision) (map[string]map[recordNodeRevisionKey]RecordNodeRevision, error) {
	result := make(map[string]map[recordNodeRevisionKey]RecordNodeRevision)
	if len(requests) == 0 {
		return result, nil
	}
	subject, err := recordAuthorizationSubject(access.actor)
	if err != nil {
		return nil, err
	}
	if subject.MemberID() == "" {
		return nil, applicationOperationForbidden()
	}
	for _, request := range requests {
		if access.tx == nil || access.projectID == "" || !workitembiz.ValidWorkItemID(request.RecordID) {
			return nil, errors.New("invalid node revision scope")
		}
	}
	raw, err := json.Marshal(requests)
	if err != nil {
		return nil, err
	}
	rows, err := access.tx.QueryContext(ctx, `WITH requests AS MATERIALIZED (
		SELECT * FROM jsonb_to_recordset($3::jsonb) AS req(record_id uuid, type_id text, flow_key text,
			node_id text, attempt integer, purpose text, role_id text, field_ids text[], member_ids text[])
	), pinned AS MATERIALIZED (
		SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.flow_key,r.flow_config_revision,r.node_lifecycle_stamp,f.snapshot,
			COALESCE((SELECT m.id FROM record_workflow_migrations m
				WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)
				ORDER BY m.record_revision DESC LIMIT 1),'') AS migration
		FROM records r
		JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (r.tenant_id,r.project_id)=($1,$2)
			AND (r.id,r.type_id,r.flow_key) IN (SELECT record_id,type_id,flow_key FROM requests)
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
			AND f.snapshot ? 'nodeFlow'
	)
	SELECT pin.id,request.node_id,request.attempt,request.purpose,request.role_id,pin.type_id,pin.flow_key,pin.flow_config_revision,
		pin.migration,pin.node_lifecycle_stamp::text,COALESCE(attempt.snapshot->>'state','inactive'),
		CASE WHEN request.purpose='action' THEN COALESCE(attempt.action_stamp::text,'') ELSE '' END,
		CASE WHEN request.purpose IN ('action','submit') THEN COALESCE(attempt.opinion_stamps->>$4::text,'') ELSE '' END,
		COALESCE(review_stamp.stamp::text,''),
		COALESCE(role_clock.generation,0),
		COALESCE((
			SELECT jsonb_agg(jsonb_build_array(chosen.field_id,COALESCE(clock.generation,0)) ORDER BY chosen.field_id COLLATE "C")
			FROM unnest(request.field_ids) chosen(field_id)
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(pin.tenant_id,pin.project_id,pin.id,chosen.field_id)
		),'[]'::jsonb),
		COALESCE((
			SELECT jsonb_agg(jsonb_build_array(clock.member_id,clock.stamp) ORDER BY clock.member_id COLLATE "C")
			FROM record_node_roster_stamps clock
			WHERE (clock.tenant_id,clock.project_id,clock.record_id,clock.flow_config_revision,clock.flow_key,clock.node_id)
				=(pin.tenant_id,pin.project_id,pin.id,pin.flow_config_revision,pin.flow_key,request.node_id)
				AND clock.member_id=ANY(request.member_ids)
		),'[]'::jsonb)
	FROM pinned pin
	JOIN requests request ON (request.record_id,request.type_id,request.flow_key)=(pin.id,pin.type_id,pin.flow_key)
	LEFT JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
		=(pin.tenant_id,pin.project_id,pin.id,request.node_id)
	LEFT JOIN record_node_review_stamps review_stamp
		ON (review_stamp.tenant_id,review_stamp.project_id,review_stamp.record_id,review_stamp.node_id,review_stamp.attempt,review_stamp.member_id,review_stamp.purpose)
		=(attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.node_id,attempt.attempt,$4,request.purpose)
	LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
		=(pin.tenant_id,pin.project_id,pin.id,request.role_id) AND request.role_id<>''
	WHERE COALESCE(attempt.attempt,0)=request.attempt
		AND EXISTS (SELECT 1 FROM jsonb_array_elements(pin.snapshot->'nodeFlow'->'nodes') definition
			WHERE definition->>'id'=request.node_id)
		AND (request.purpose='assignees' OR (request.purpose IN ('action','submit','review_trim','review_add','review_issue') AND attempt.snapshot->>'state'='active'))`,
		subject.TenantID(), access.projectID, string(raw), subject.MemberID(), access.admin)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id string
		var fact recordNodeRevisionFacts
		err := row.Scan(&id, &fact.NodeID, &fact.Attempt, &fact.Purpose, &fact.RoleID, &fact.typeID, &fact.workflow, &fact.configRevision,
			&fact.migration, &fact.lifecycle, &fact.phase, &fact.action, &fact.ownOpinion, &fact.reviewStamp, &fact.roleGeneration, &fact.fields, &fact.roster)
		if err != nil {
			return struct{}{}, err
		}
		revision, err := fact.revision(subject.TenantID(), access.projectID, id, subject.MemberID())
		if result[id] == nil {
			result[id] = make(map[recordNodeRevisionKey]RecordNodeRevision)
		}
		result[id][fact.recordNodeRevisionKey] = revision
		return struct{}{}, err
	})
	return result, err
}

func (access recordAccess) requireRecordNodeRevision(ctx context.Context, record workitembiz.Record, request recordNodeRevisionRequest,
	expected RecordNodeRevision,
) error {
	if !expected.Valid() {
		return invalid("invalid_revision", "须提供当前节点修订号")
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, []recordNodeRevisionRequest{request})
	if err != nil {
		return err
	}
	if revisions[request.recordNodeRevisionKey] != expected {
		return conflict("stale_revision", "流程节点已更新，请刷新后重试")
	}
	return nil
}

func normalizeRecordNodeRevisionIDs(ids []string) []string {
	normalized := slices.Clone(ids)
	slices.Sort(normalized)
	return slices.Compact(normalized)
}
