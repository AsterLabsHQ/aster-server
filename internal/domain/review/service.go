// Package review implements the review bounded context owning
// record_review_issues and record_node_review_stamps.
package review

import (
	"context"
	"database/sql"
	"errors"
	"regexp"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/reviewkit"
)

type (
	Actor                        = reviewkit.Actor
	RecordNodeRevision           = reviewkit.RecordNodeRevision
	RevisionPurpose              = reviewkit.RevisionPurpose
	TrimRecordReviewElementInput = reviewkit.TrimRecordReviewElementInput
	AddRecordReviewElementInput  = reviewkit.AddRecordReviewElementInput
	RaiseRecordReviewIssueInput  = reviewkit.RaiseRecordReviewIssueInput
	RaisedRecordReviewIssue      = reviewkit.RaisedRecordReviewIssue
	RecordReviewIssue            = reviewkit.RecordReviewIssue
	RecordReviewIssuePage        = reviewkit.RecordReviewIssuePage
	RecordReviewIssueQuery       = reviewkit.RecordReviewIssueQuery
	ReviewIssueGateMove          = reviewkit.ReviewIssueGateMove
	MoveReviewIssueGatesInput    = reviewkit.MoveReviewIssueGatesInput
	ClosedReviewGate             = reviewkit.ClosedReviewGate
	Collaborators                = reviewkit.Collaborators
)

const (
	RevisionPurposeTrim  = reviewkit.RevisionPurposeTrim
	RevisionPurposeAdd   = reviewkit.RevisionPurposeAdd
	RevisionPurposeIssue = reviewkit.RevisionPurposeIssue
)

var (
	configIdentifier         = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	errCollaboratorsRequired = errors.New("review: transactional collaborators are required")
)

const recordWorkflowEpochForRecordSQL = reviewkit.RecordWorkflowEpochForRecordSQL

const upsertReviewStampSQL = `INSERT INTO record_node_review_stamps
	(tenant_id,project_id,record_id,node_id,attempt,member_id,purpose) VALUES ($1,$2,$3,$4,$5,$6,$7)
	ON CONFLICT (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)
	DO UPDATE SET stamp=gen_random_uuid()`

// Service owns review element actions, review issue lifecycle, and review gate state.
type Service struct {
	tx            *platformdb.TxManager
	collaborators reviewkit.Collaborators
}

// NewService constructs a review Service backed by tx and transaction-bound collaborators.
func NewService(tx *platformdb.TxManager, collaborators reviewkit.Collaborators) *Service {
	return &Service{tx: tx, collaborators: collaborators}
}

// Writer returns the review domain's transaction-bound hooks for workflow migration and gate queries.
func Writer() reviewkit.Writer {
	return reviewkit.Writer{
		MoveReviewIssueGates: MoveReviewIssueGatesTx,
		HasOpenReviewIssues:  HasOpenReviewIssuesTx,
		ClosedIssueSources:   ClosedIssueSourcesTx,
		LoadClosedReviewGate: LoadClosedReviewGateTx,
	}
}

// EventContext attaches review gates and the work item event hooks used by writes.
func (s *Service) EventContext(ctx context.Context) context.Context {
	if s.collaborators.WithEventHooks != nil {
		ctx = s.collaborators.WithEventHooks(ctx)
	}
	return reviewkit.WithWriter(ctx, Writer())
}

// Consume the caller's proof only after admitting the exact command and target.
// Stamp updates roll back with the command and are intentionally member-specific.
func consumeReviewRevisionStampTx(ctx context.Context, tx *sql.Tx, scope reviewkit.ReviewNodeWriteScope,
	tenantID, projectID, nodeID string, attempt int, purpose reviewkit.RevisionPurpose, expected reviewkit.RecordNodeRevision,
) error {
	if err := scope.RequireReviewRevision(ctx, expected); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, upsertReviewStampSQL, tenantID, projectID, scope.SourceID, nodeID, attempt, scope.MemberID, purpose)
	return err
}

func applicationOperationForbidden() error {
	return errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func invisibleRecord() error {
	return errs.NotFound("record_not_found", "工作项不存在或无法访问")
}
