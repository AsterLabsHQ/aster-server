package store

import (
	"context"
	"database/sql"
)

// These fixtures exercise native graph transitions and business errors without
// creating a public synchronous command or allowing benchmark callers to use it.
func (s *Store) RecordNodeFlow(ctx context.Context, actor Principal, projectID, recordID string) (RecordNodeFlow, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordNodeFlow{}, err
	}
	defer tx.Rollback()
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "node_attempt.read")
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
	result, err := projectNodeFlowForNativeFixture(ctx, access, record, flow, state)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ActOnRecordNode(ctx context.Context, actor Principal, projectID, recordID, nodeID string, input RecordNodeActionInput) (RecordNodeFlow, error) {
	ctx = s.withNotificationWriter(ctx)
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return RecordNodeFlow{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	defer tx.Rollback()
	access, configRevision, err := loadNodeActionMemberAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	prepared, err := access.prepareRecordNodeAction(ctx, configRevision, recordID, nodeID, input, false)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	changed, err := prepared.apply(ctx, access)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	record, flow, state := prepared.mutation.record, prepared.flow, prepared.state
	if changed {
		record, err = findRecord(ctx, tx, actor.TenantID, access.projectID, recordID)
		if err != nil {
			return RecordNodeFlow{}, err
		}
		flow, state, err = loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, access.projectID, recordID)
		if err != nil {
			return RecordNodeFlow{}, err
		}
	}
	result, err := projectNodeFlowForNativeFixture(ctx, access, record, flow, state)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordNodeFlow{}, err
	}
	return result, nil
}

func (access recordAccess) prepareRecordNodeAction(ctx context.Context, configRevision int64, recordID, nodeID string,
	input RecordNodeActionInput, batch bool) (*preparedRecordNodeAction, error) {
	admission, err := access.loadRecordNodeActionAdmission(ctx, recordID, nodeID, input, batch)
	if err != nil {
		return nil, err
	}
	prepared, err := access.prepareAdmittedRecordNodeAction(ctx, configRevision, admission)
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

func (access recordAccess) previewRecordNodeBatchAction(ctx context.Context, configRevision int64, recordID, nodeID string,
	input RecordNodeActionInput, attachmentClaims map[string]string) error {
	prepared, err := access.prepareRecordNodeAction(ctx, configRevision, recordID, nodeID, input, true)
	if err != nil {
		return err
	}
	return access.previewPreparedRecordNodeAction(ctx, prepared, attachmentClaims)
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

func projectNodeFlowForNativeFixture(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot,
	state recordNodeState,
) (RecordNodeFlow, error) {
	result, err := projectNodeFlowForAccess(ctx, access, record, flow, state)
	if err != nil {
		return RecordNodeFlow{}, err
	}

	byID := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	var requests []recordNodeRevisionRequest
	for _, node := range result.Nodes {
		// A native test uses the engine precondition even in tests that will
		// deliberately fail admission. The public projection above is unchanged.
		definition := byID[node.NodeID]
		if node.State == nodeActive && definition.Completion != automaticNodeCompletion && !access.actor.IsApplication() {
			request, err := access.nodeActionRevisionRequest(ctx, record, definition, node.Attempt, flow)
			if err != nil {
				return RecordNodeFlow{}, err
			}
			requests = append(requests, request)
		}
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		node.ActionRevision = revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeActionRevision}]
	}
	return result, nil
}
