package review

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
)

// The source alias is r. An issue keeps its historical origin while a workflow
// migration can move the gate to an explicitly mapped node and workflow visit.
const currentReviewIssueSourceSQL = reviewtx.CurrentReviewIssueSourceSQL

// issue is the child record. Its current pinned status taxonomy can differ
// from the project's latest definition or from the source work item's flow.
const reviewIssueClosedSQL = reviewtx.ReviewIssueClosedSQL

const selectHasOpenReviewIssuesSQL = `SELECT EXISTS (
	SELECT 1 FROM record_review_issues receipt
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
	JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
	WHERE (receipt.tenant_id,receipt.project_id,receipt.source_record_id,receipt.gate_node_id)=($1,$2,$3,$4)
		AND receipt.gate_from_attempt<=$5 AND ` + currentReviewIssueSourceSQL + `
		AND NOT ` + reviewIssueClosedSQL + `
)`

const selectClosedReviewIssueSourcesSQL = `SELECT DISTINCT receipt.source_record_id FROM record_review_issues receipt
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
	WHERE (receipt.tenant_id,receipt.project_id)=($1,$2) AND receipt.issue_record_id=ANY($3::uuid[])
		AND r.deleted_at IS NULL AND r.archived_at IS NULL AND ` + currentReviewIssueSourceSQL

const selectClosedReviewGateSQL = `SELECT r.id,r.flow_key,attempt.node_id,attempt.attempt
	FROM record_review_issues receipt
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
	JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
	JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
		=(r.tenant_id,r.project_id,r.id,receipt.gate_node_id)
	WHERE (receipt.tenant_id,receipt.project_id,receipt.issue_record_id)=($1,$2,$3)
		AND r.deleted_at IS NULL AND r.archived_at IS NULL AND ` + currentReviewIssueSourceSQL + `
		AND attempt.attempt>=receipt.gate_from_attempt AND attempt.snapshot->>'state'='active'
		AND ` + reviewIssueClosedSQL

const moveReviewIssueGatesSQL = `UPDATE record_review_issues receipt
	SET gate_node_id=move.target_node_id,gate_workflow_epoch=$4,gate_from_attempt=move.from_attempt
	FROM jsonb_to_recordset($5::jsonb) move(source_node_id text,target_node_id text,from_attempt integer)
	WHERE (receipt.tenant_id,receipt.project_id,receipt.source_record_id,receipt.gate_node_id)=($1,$2,$3,move.source_node_id)
		AND receipt.gate_workflow_epoch=(SELECT COALESCE(max(record_revision),0) FROM record_workflow_migrations
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND record_revision<$4)`

// HasOpenReviewIssuesTx reports whether the target node attempt has any open blocking review issue.
func HasOpenReviewIssuesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sourceRecordID, nodeID string, attempt int) (bool, error) {
	var blocked bool
	err := tx.QueryRowContext(ctx, selectHasOpenReviewIssuesSQL,
		tenantID, projectID, sourceRecordID, nodeID, attempt).Scan(&blocked)
	return blocked, err
}

// ClosedIssueSourcesTx returns active source work items whose current workflow epoch references any of issueIDs.
func ClosedIssueSourcesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, issueIDs []string) ([]string, error) {
	if len(issueIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, selectClosedReviewIssueSourcesSQL, tenantID, projectID, issueIDs)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

// LoadClosedReviewGateTx returns the active node gate unblocked by a closed review issue, if any.
func LoadClosedReviewGateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (reviewmodel.ClosedReviewGate, error) {
	var gate reviewmodel.ClosedReviewGate
	err := tx.QueryRowContext(ctx, selectClosedReviewGateSQL, tenantID, projectID, issueRecordID).
		Scan(&gate.RecordID, &gate.WorkflowID, &gate.NodeID, &gate.Attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return gate, nil
	}
	if err != nil {
		return reviewmodel.ClosedReviewGate{}, err
	}
	gate.Present = true
	return gate, nil
}

// MoveReviewIssueGatesTx attaches prior workflow-epoch issue gates to their mapped target nodes
// after the workflow migration receipt has been inserted inside tx.
func MoveReviewIssueGatesTx(ctx context.Context, tx *sql.Tx, input reviewmodel.MoveReviewIssueGatesInput) error {
	if len(input.Moves) == 0 {
		return nil
	}
	moves, err := json.Marshal(input.Moves)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, moveReviewIssueGatesSQL,
		input.TenantID, input.ProjectID, input.SourceRecordID, input.NewWorkflowEpoch, string(moves))
	return err
}
