package workitem

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

const recordNodeActionRevision recordNodeRevisionPurpose = "action"

// NativeNodeFixture exposes synchronous native node graph helpers for
// integration test suites without adding public synchronous commands on Service.
type NativeNodeFixture struct {
	s *Service
}

// NewNativeNodeFixture binds a NativeNodeFixture to s.
func NewNativeNodeFixture(s *Service) NativeNodeFixture {
	return NativeNodeFixture{s: s}
}

// RecordNodeFlow returns the node-flow projection with native action revisions
// populated for active manual nodes.
func (f NativeNodeFixture) RecordNodeFlow(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.RecordNodeFlow, error) {
	var result workitembiz.RecordNodeFlow
	err := f.s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "node_attempt.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		result, err = f.projectNodeFlowForNativeFixture(ctx, access, record, flow, state)
		return err
	})
	return result, err
}

// ActOnRecordNode applies a single node action synchronously in one transaction.
func (f NativeNodeFixture) ActOnRecordNode(ctx context.Context, actor workitembiz.Actor, projectID, recordID, nodeID string, input workitembiz.RecordNodeActionInput) (workitembiz.RecordNodeFlow, error) {
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	var result workitembiz.RecordNodeFlow
	err := f.s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := loadNodeActionMemberAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		prepared, err := f.prepareNativeRecordNodeAction(ctx, access, configRevision, recordID, nodeID, input, false)
		if err != nil {
			return err
		}
		changed, err := f.s.applyPreparedRecordNodeAction(ctx, access, prepared)
		if err != nil {
			return err
		}
		record, flow, state := prepared.mutation.record, prepared.flow, prepared.state
		if changed {
			record, err = findFullRecord(ctx, tx, actor.TenantID(), access.projectID, recordID)
			if err != nil {
				return err
			}
			flow, state, err = loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID(), access.projectID, recordID)
			if err != nil {
				return err
			}
		}
		result, err = f.projectNodeFlowForNativeFixture(ctx, access, record, flow, state)
		return err
	})
	return result, err
}

// PreviewNativeBatchNodeActions dry-runs native batch node actions synchronously.
func (f NativeNodeFixture) PreviewNativeBatchNodeActions(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchNodeActionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return workitembiz.RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	var preview workitembiz.RecordBatchUpdatePreview
	err = f.s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		preview = workitembiz.RecordBatchUpdatePreview{
			ConfigRevision: revision,
			CanApply:       true,
			Items:          make([]RecordBatchUpdatePreviewItem, 0, len(plan.items)),
		}
		attachmentClaims := make(map[string]string)
		for _, row := range plan.items {
			item := RecordBatchUpdatePreviewItem{ID: row.ID, Allowed: true}
			prepared, err := f.prepareNativeRecordNodeAction(ctx, access, revision, row.ID, row.NodeID, row.RecordNodeActionInput, true)
			if err == nil {
				err = f.s.previewPreparedRecordNodeAction(ctx, access, prepared, attachmentClaims)
			}
			if err != nil {
				var problem *errs.Error
				if !errors.As(err, &problem) || problem.Status < 400 || problem.Status >= 500 {
					return err
				}
				item.Allowed, item.Code, item.Message = false, problem.Code, problem.Message
				preview.CanApply = false
			}
			preview.Items = append(preview.Items, item)
		}
		if preview.CanApply {
			preview.PreviewHash = hex.EncodeToString(plan.digest[:])
		}
		return nil
	})
	return preview, err
}

// ApplyNativeBatchNodeActions applies native batch node actions synchronously in one transaction.
func (f NativeNodeFixture) ApplyNativeBatchNodeActions(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchNodeActionInput) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return err
	}
	if input.PreviewHash != hex.EncodeToString(plan.digest[:]) {
		return conflict("invalid_record_batch_preview", "批量节点操作内容或修订号已变化，请重新预检")
	}
	return f.s.writeProject(ctx, actor, projectID, "", func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		attachmentClaims := make(map[string]string)
		for _, row := range plan.items {
			prepared, err := f.prepareNativeRecordNodeAction(ctx, access, revision, row.ID, row.NodeID, row.RecordNodeActionInput, true)
			if err != nil {
				return err
			}
			if err := f.s.previewPreparedRecordNodeAction(ctx, access, prepared, attachmentClaims); err != nil {
				return err
			}
		}
		for _, row := range plan.items {
			prepared, err := f.prepareNativeRecordNodeAction(ctx, access, revision, row.ID, row.NodeID, row.RecordNodeActionInput, true)
			if err != nil {
				return err
			}
			if _, err := f.s.applyPreparedRecordNodeAction(ctx, access, prepared); err != nil {
				return err
			}
		}
		return nil
	})
}

// AdmitRecordNodeSubmission checks node submission admission without committing changes.
func (f NativeNodeFixture) AdmitRecordNodeSubmission(ctx context.Context, actor workitembiz.Actor, projectID, recordID, nodeID string,
	input workitembiz.RecordNodeActionInput, batch bool,
) error {
	tx, err := f.s.tx.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	access, revision, err := loadNodeActionMemberAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	_, err = access.admitRecordNodeAction(ctx, revision, recordID, nodeID, input, batch)
	return err
}

func (f NativeNodeFixture) prepareNativeRecordNodeAction(ctx context.Context, access recordAccess, configRevision int64,
	recordID, nodeID string, input workitembiz.RecordNodeActionInput, batch bool,
) (*preparedRecordNodeAction, error) {
	admission, err := access.loadRecordNodeActionAdmission(ctx, recordID, nodeID, input, batch)
	if err != nil {
		return nil, err
	}
	prepared, err := f.s.prepareAdmittedRecordNodeAction(ctx, access, configRevision, admission)
	if err != nil {
		return nil, err
	}
	request, err := access.nodeActionRevisionRequest(ctx, admission.record, admission.node, input.Attempt, admission.flow)
	if err != nil {
		return nil, err
	}
	if err := access.requireRecordNodeRevision(ctx, admission.record, request, input.Revision); err != nil {
		return nil, err
	}
	return prepared, nil
}

func (f NativeNodeFixture) projectNodeFlowForNativeFixture(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot,
	state recordNodeState,
) (workitembiz.RecordNodeFlow, error) {
	result, err := f.s.projectNodeFlowForAccess(ctx, access, record, flow, state)
	if err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	byID := make(map[string]configmodel.ProjectWorkflowNode, len(flow.NodeFlow.Nodes))
	for _, node := range flow.NodeFlow.Nodes {
		byID[node.ID] = node
	}
	var requests []recordNodeRevisionRequest
	for _, node := range result.Nodes {
		definition := byID[node.NodeID]
		if node.State == nodeActive && definition.Completion != automaticNodeCompletion && !access.actor.IsApplication() {
			request, err := access.nodeActionRevisionRequest(ctx, record, definition, node.Attempt, flow)
			if err != nil {
				return workitembiz.RecordNodeFlow{}, err
			}
			requests = append(requests, request)
		}
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		node.ActionRevision = revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeActionRevision}]
	}
	return result, nil
}

func (access recordAccess) nodeActionRevisionRequest(ctx context.Context, record workitembiz.Record, node configmodel.ProjectWorkflowNode,
	attempt int, flow recordFlowSnapshot,
) (recordNodeRevisionRequest, error) {
	request := recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: node.ID, Attempt: attempt, Purpose: recordNodeActionRevision,
	}}
	form := flow.Forms[node.FormID]
	policies, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return recordNodeRevisionRequest{}, err
	}
	var fields []configmodel.Field
	if form != nil {
		fields = form.Fields
	}
	for _, field := range fields {
		current, exists := policies[field.ID]
		if !exists || field.Kind == formulaFieldKind {
			continue
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, record, current, false)
		if err != nil {
			return recordNodeRevisionRequest{}, err
		}
		if !allowed {
			continue
		}
		allowed, err = access.allowsRecordFieldWrite(ctx, record, fieldDefinitionAccess(field), false)
		if err != nil {
			return recordNodeRevisionRequest{}, err
		}
		if allowed {
			request.FieldIDs = append(request.FieldIDs, field.ID)
		}
	}
	for _, edge := range flow.NodeFlow.Edges {
		if edge.From != node.ID || edge.Condition == nil {
			continue
		}
		field, exists := policies[edge.Condition.FieldID]
		if !exists {
			continue
		}
		readable, err := access.allowsRecordField(ctx, record, field.read, false)
		if err != nil {
			return recordNodeRevisionRequest{}, err
		}
		if readable {
			request.FieldIDs = append(request.FieldIDs, edge.Condition.FieldID)
		}
	}
	request.FieldIDs = normalizeRecordNodeRevisionIDs(request.FieldIDs)
	return request, nil
}
