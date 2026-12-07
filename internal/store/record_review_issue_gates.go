package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/reviewkit"
)

const (
	reviewIssuesOpenCode           = "review_issues_open"
	crossSpaceReviewIssuesOpenCode = crossspacekit.ReviewIssuesOpenCode
	currentReviewIssueSourceSQL    = reviewkit.CurrentReviewIssueSourceSQL
	reviewIssueClosedSQL           = reviewkit.ReviewIssueClosedSQL
)

func (access recordAccess) requireReviewIssuesClosed(ctx context.Context, sourceID string, node ProjectWorkflowNode, attempt int) error {
	if node.Issues == nil || node.Issues.BlockCompletion != ReviewIssuesBlockOpen {
		return nil
	}
	return access.requireNoOpenReviewIssues(ctx, sourceID, node.ID, attempt)
}

func (access recordAccess) requireNoOpenReviewIssues(ctx context.Context, sourceID, nodeID string, attempt int) error {
	query := reviewkit.WriterFrom(ctx).HasOpenReviewIssues
	if query == nil {
		var hasRows bool
		if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)
		)`, access.actor.TenantID, access.projectID, sourceID).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			return errMissingReviewWriter
		}
		return nil
	}
	blocked, err := query(ctx, access.tx, access.actor.TenantID, access.projectID, sourceID, nodeID, attempt)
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
	query := reviewkit.WriterFrom(ctx).ClosedIssueSources
	if query == nil {
		var hasRows bool
		if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id)=($1,$2) AND issue_record_id=ANY($3::uuid[])
		)`, access.actor.TenantID, access.projectID, issueIDs).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			return errMissingReviewWriter
		}
		return nil
	}
	sources, err := query(ctx, access.tx, access.actor.TenantID, access.projectID, issueIDs)
	if err != nil {
		return err
	}
	_, err = reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, sources...)
	return err
}

func loadCrossSpaceClosedReviewGateWithWriter(reviewWriter reviewkit.Writer) func(context.Context, *sql.Tx, string, string, string) (crossspacekit.ReviewGate, error) {
	return func(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (crossspacekit.ReviewGate, error) {
		if reviewWriter.LoadClosedReviewGate == nil {
			var hasRows bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id,issue_record_id)=($1,$2,$3)
			)`, tenantID, projectID, issueRecordID).Scan(&hasRows); err != nil {
				return crossspacekit.ReviewGate{}, err
			}
			if hasRows {
				return crossspacekit.ReviewGate{}, errMissingReviewWriter
			}
			return crossspacekit.ReviewGate{}, nil
		}
		gate, err := reviewWriter.LoadClosedReviewGate(ctx, tx, tenantID, projectID, issueRecordID)
		if err != nil {
			return crossspacekit.ReviewGate{}, err
		}
		return crossspacekit.ReviewGate{
			Present:    gate.Present,
			RecordID:   gate.RecordID,
			WorkflowID: gate.WorkflowID,
			NodeID:     gate.NodeID,
			Attempt:    gate.Attempt,
		}, nil
	}
}
