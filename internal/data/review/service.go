// Package review implements the review bounded context owning
// record_review_issues and record_node_review_stamps.
package review

import (
	"context"
	"database/sql"
	"errors"
	"regexp"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
)

type (
	RecordNodeRevision        = reviewmodel.RecordNodeRevision
	RevisionPurpose           = reviewmodel.RevisionPurpose
	ReviewIssueGateMove       = reviewmodel.ReviewIssueGateMove
	MoveReviewIssueGatesInput = reviewmodel.MoveReviewIssueGatesInput
	ClosedReviewGate          = reviewmodel.ClosedReviewGate
	Collaborators             = reviewtx.Collaborators
)

const (
	RevisionPurposeTrim  = reviewmodel.RevisionPurposeTrim
	RevisionPurposeAdd   = reviewmodel.RevisionPurposeAdd
	RevisionPurposeIssue = reviewmodel.RevisionPurposeIssue
)

var (
	configIdentifier         = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	errCollaboratorsRequired = errors.New("review: transactional collaborators are required")
)

const recordWorkflowEpochForRecordSQL = reviewtx.RecordWorkflowEpochForRecordSQL

const upsertReviewStampSQL = `INSERT INTO record_node_review_stamps
	(tenant_id,project_id,record_id,node_id,attempt,member_id,purpose) VALUES ($1,$2,$3,$4,$5,$6,$7)
	ON CONFLICT (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)
	DO UPDATE SET stamp=gen_random_uuid()`

// Service owns review element actions, review issue lifecycle, and review gate state.
type Service struct {
	tx            *platformdb.TxManager
	collaborators reviewtx.Collaborators
}

// NewService constructs a review Service backed by tx and transaction-bound collaborators.
func NewService(tx *platformdb.TxManager, collaborators reviewtx.Collaborators) *Service {
	return &Service{tx: tx, collaborators: collaborators}
}

// Writer returns the review domain's transaction-bound hooks for workflow migration and gate queries.
func Writer() reviewtx.Writer {
	w := GateReader()
	w.MoveReviewIssueGates = MoveReviewIssueGatesTx
	return w
}

// GateReader provides gate queries without workflow migration.
func GateReader() reviewtx.Writer {
	return reviewtx.Writer{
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
	return reviewtx.WithWriter(ctx, Writer())
}

// Consume the caller's proof only after admitting the exact command and target.
// Stamp updates roll back with the command and are intentionally member-specific.
func consumeReviewRevisionStampTx(ctx context.Context, tx *sql.Tx, scope reviewmodel.ReviewNodeWriteScope,
	tenantID, projectID, nodeID string, attempt int, purpose reviewmodel.RevisionPurpose, expected reviewmodel.RecordNodeRevision,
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
