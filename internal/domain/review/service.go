// Package review implements the review bounded context owning
// record_review_issues and record_node_review_stamps.
package review

import (
	"context"
	"database/sql"
	"errors"
	"regexp"

	"ones.local/backend/internal/contracts/reviewcontract"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

type (
	Actor                        = reviewcontract.Actor
	RecordNodeRevision           = reviewcontract.RecordNodeRevision
	RevisionPurpose              = reviewcontract.RevisionPurpose
	TrimRecordReviewElementInput = reviewcontract.TrimRecordReviewElementInput
	AddRecordReviewElementInput  = reviewcontract.AddRecordReviewElementInput
	RaiseRecordReviewIssueInput  = reviewcontract.RaiseRecordReviewIssueInput
	RaisedRecordReviewIssue      = reviewcontract.RaisedRecordReviewIssue
	RecordReviewIssue            = reviewcontract.RecordReviewIssue
	RecordReviewIssuePage        = reviewcontract.RecordReviewIssuePage
	RecordReviewIssueQuery       = reviewcontract.RecordReviewIssueQuery
	ReviewIssueGateMove          = reviewcontract.ReviewIssueGateMove
	MoveReviewIssueGatesInput    = reviewcontract.MoveReviewIssueGatesInput
	ClosedReviewGate             = reviewcontract.ClosedReviewGate
	Collaborators                = reviewcontract.Collaborators
)

const (
	RevisionPurposeTrim  = reviewcontract.RevisionPurposeTrim
	RevisionPurposeAdd   = reviewcontract.RevisionPurposeAdd
	RevisionPurposeIssue = reviewcontract.RevisionPurposeIssue
)

var (
	configIdentifier         = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	errCollaboratorsRequired = errors.New("review: transactional collaborators are required")
)

const recordWorkflowEpochForRecordSQL = reviewcontract.RecordWorkflowEpochForRecordSQL

const upsertReviewStampSQL = `INSERT INTO record_node_review_stamps
	(tenant_id,project_id,record_id,node_id,attempt,member_id,purpose) VALUES ($1,$2,$3,$4,$5,$6,$7)
	ON CONFLICT (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)
	DO UPDATE SET stamp=gen_random_uuid()`

// Service owns review element actions, review issue lifecycle, and review gate state.
type Service struct {
	tx            *platformdb.TxManager
	collaborators reviewcontract.Collaborators
}

// NewService constructs a review Service backed by tx and transaction-bound collaborators.
func NewService(tx *platformdb.TxManager, collaborators reviewcontract.Collaborators) *Service {
	return &Service{tx: tx, collaborators: collaborators}
}

// Writer returns the review domain's transaction-bound hooks for workflow migration and gate queries.
func Writer() reviewcontract.Writer {
	return reviewcontract.Writer{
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
	return reviewcontract.WithWriter(ctx, Writer())
}

// Consume the caller's proof only after admitting the exact command and target.
// Stamp updates roll back with the command and are intentionally member-specific.
func consumeReviewRevisionStampTx(ctx context.Context, tx *sql.Tx, scope reviewcontract.ReviewNodeWriteScope,
	tenantID, projectID, nodeID string, attempt int, purpose reviewcontract.RevisionPurpose, expected reviewcontract.RecordNodeRevision,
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
