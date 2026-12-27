package model

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// ErrReviewIssueNeedsExclusiveProject requests a new transaction for graph-affecting issue creation.
var ErrReviewIssueNeedsExclusiveProject = errors.New("review issue requires the exclusive project lock")

// ReviewIssueConfig carries the pinned node's configured issue type and relation.
type ReviewIssueConfig struct {
	TypeID     string
	RelationID string
}

// CreateIssueRecordInput holds the validated fields for creating a review issue work item.
type CreateIssueRecordInput struct {
	TypeID      string
	Title       string
	Values      map[string]json.RawMessage
	AssigneeIDs []string
	RelationID  string
	Direction   string
}

// PreparedReviewElementAdd holds a validated deliverable generation entry ready to persist
// inside the caller's transaction after the review revision stamp has been consumed.
type PreparedReviewElementAdd struct {
	CreateDeliverable func(ctx context.Context) (string, error)
}

// PreparedReviewElementTrim separates the planning binding from the work item lifecycle change.
type PreparedReviewElementTrim struct {
	TrimBinding       func(context.Context) error
	DeleteDeliverable func(context.Context) error
}

// PreparedReviewIssueRecord holds a validated issue creation ready to stage and finalize
// inside the caller's transaction around inserting the record_review_issues receipt.
type PreparedReviewIssueRecord struct {
	StageRecordAndLinks func(ctx context.Context) (issueRecordID string, err error)
	FinishAndEmitEvent  func(ctx context.Context, binding event.ReviewFacts) error
}

// ReviewNodeWriteScope holds the locked project, source record, and active node context
// bound to the caller's *sql.Tx.
type ReviewNodeWriteScope struct {
	SourceID           string
	SourceTypeID       string
	SourceWorkflowID   string
	FlowConfigRevision int64
	WorkflowEpoch      int64
	MemberID           string
	Admin              bool
	IssueConfig        *ReviewIssueConfig

	RequireRecordVisibility    func(ctx context.Context, recordID string, activeOnly bool) error
	CheckRecordVisibility      func(ctx context.Context, recordID string, deleted bool) error
	RequireReviewRevision      func(ctx context.Context, expected RecordNodeRevision) error
	CurrentReviewRevision      func(ctx context.Context) (RecordNodeRevision, error)
	PrepareTrimDeliverable     func(ctx context.Context, deliverableID string) (PreparedReviewElementTrim, error)
	PrepareAddReviewElement    func(ctx context.Context, elementKey string) (PreparedReviewElementAdd, error)
	FinalizeReviewElementWrite func(ctx context.Context, eventType, deliverableID string) (json.RawMessage, error)
	PrepareIssueRecord         func(ctx context.Context, input CreateIssueRecordInput) (PreparedReviewIssueRecord, error)
}

// ReviewIssueReadScope holds the authorized read context bound to the caller's read-only *sql.Tx.
type ReviewIssueReadScope struct {
	MemberID            string
	Admin               bool
	LoadCurrentNodeJSON func(ctx context.Context, nodeID string) ([]byte, error)
	CanReadNodeJSON     func(ctx context.Context, rawNode []byte) (bool, error)
}
