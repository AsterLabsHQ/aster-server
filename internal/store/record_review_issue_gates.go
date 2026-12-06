package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/crossspacekit"
)

const (
	reviewIssuesOpenCode           = "review_issues_open"
	crossSpaceReviewIssuesOpenCode = crossspacekit.ReviewIssuesOpenCode
)

// The source alias is r. An issue keeps its historical origin while a workflow
// migration can move the gate to an explicitly mapped node and workflow visit.
const currentReviewIssueSourceSQL = `receipt.gate_workflow_epoch=` + recordWorkflowEpochForRecordSQL

// issue is the child record. Its current pinned status taxonomy can differ
// from the project's latest definition or from the source work item's flow.
const reviewIssueClosedSQL = `(issue.deleted_at IS NOT NULL OR issue.archived_at IS NOT NULL OR EXISTS (
	SELECT 1 FROM project_record_flows issue_flow
	CROSS JOIN LATERAL jsonb_array_elements(issue_flow.snapshot->'statuses') status(definition)
	WHERE (issue_flow.tenant_id,issue_flow.project_id,issue_flow.config_revision,issue_flow.type_id,issue_flow.flow_key)
		=(issue.tenant_id,issue.project_id,issue.flow_config_revision,issue.type_id,issue.flow_key)
		AND status.definition->>'id'=issue.status AND status.definition->>'category'='done'
))`

func (access recordAccess) requireReviewIssuesClosed(ctx context.Context, sourceID string, node ProjectWorkflowNode, attempt int) error {
	if node.Issues == nil || node.Issues.BlockCompletion != ReviewIssuesBlockOpen {
		return nil
	}
	return access.requireNoOpenReviewIssues(ctx, sourceID, node.ID, attempt)
}

func (access recordAccess) requireNoOpenReviewIssues(ctx context.Context, sourceID, nodeID string, attempt int) error {
	var blocked bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_review_issues receipt
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
		JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
		WHERE (receipt.tenant_id,receipt.project_id,receipt.source_record_id,receipt.gate_node_id)=($1,$2,$3,$4)
			AND receipt.gate_from_attempt<=$5 AND `+currentReviewIssueSourceSQL+`
			AND NOT `+reviewIssueClosedSQL+`
	)`, access.actor.TenantID, access.projectID, sourceID, nodeID, attempt).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return conflict(reviewIssuesOpenCode, "请先关闭节点中尚未处理完的评审问题")
	}
	return nil
}

// Archiving or recycling an issue closes it independently of its status.
// Batch callers invoke this after writing every selected lifecycle change.
func (access recordAccess) reconcileClosedReviewIssues(ctx context.Context, issueIDs ...string) error {
	if len(issueIDs) == 0 {
		return nil
	}
	sources, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT DISTINCT receipt.source_record_id FROM record_review_issues receipt
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
		WHERE (receipt.tenant_id,receipt.project_id)=($1,$2) AND receipt.issue_record_id=ANY($3::uuid[])
			AND r.deleted_at IS NULL AND r.archived_at IS NULL AND `+currentReviewIssueSourceSQL,
		access.actor.TenantID, access.projectID, issueIDs)
	if err != nil {
		return err
	}
	_, err = reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, sources...)
	return err
}

func loadCrossSpaceClosedReviewGate(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (crossspacekit.ReviewGate, error) {
	var gate crossspacekit.ReviewGate
	err := tx.QueryRowContext(ctx, `SELECT r.id,r.flow_key,attempt.node_id,attempt.attempt
		FROM record_review_issues receipt
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
		JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
		JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
			=(r.tenant_id,r.project_id,r.id,receipt.gate_node_id)
		WHERE (receipt.tenant_id,receipt.project_id,receipt.issue_record_id)=($1,$2,$3)
			AND r.deleted_at IS NULL AND r.archived_at IS NULL AND `+currentReviewIssueSourceSQL+`
			AND attempt.attempt>=receipt.gate_from_attempt AND attempt.snapshot->>'state'='active'
			AND `+reviewIssueClosedSQL, tenantID, projectID, issueRecordID).
		Scan(&gate.RecordID, &gate.WorkflowID, &gate.NodeID, &gate.Attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return gate, nil
	}
	if err != nil {
		return crossspacekit.ReviewGate{}, err
	}
	gate.Present = true
	return gate, nil
}
