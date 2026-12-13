package review

import (
	"context"
	"encoding/json"
)

// Reviews is the set of operations that do not need a multi-step command.
type Reviews interface {
	AddRecordReviewElement(context.Context, Actor, string, string, string, AddRecordReviewElementInput) (json.RawMessage, error)
	RecordReviewIssues(context.Context, Actor, string, string, string, int, RecordReviewIssueQuery) (RecordReviewIssuePage, error)
}

// Operations exposes review actions to transport adapters.
type Operations interface {
	Reviews
	TrimRecordReviewElement(context.Context, Actor, string, string, string, TrimRecordReviewElementInput) (json.RawMessage, error)
	RaiseRecordReviewIssue(context.Context, Actor, string, string, string, RaiseRecordReviewIssueInput) (RaisedRecordReviewIssue, error)
}

// Repo prepares each action once and opens a fresh write scope for every attempt.
type Repo interface {
	Reviews
	PrepareIssue(Actor, string, string, string, RaiseRecordReviewIssueInput) (IssueCommand, error)
	PrepareTrim(Actor, string, string, string, TrimRecordReviewElementInput) (TrimCommand, error)
}

type IssueCommand interface {
	WithIssue(ctx context.Context, shared bool, run func(context.Context, IssueWrite) error) error
}

type IssueWrite interface {
	StageRecordAndLinks(context.Context) (string, error)
	BindGate(ctx context.Context, issueID string) error
	FinishAndEmitEvent(context.Context) error
	Result(ctx context.Context, issueID string) (RaisedRecordReviewIssue, error)
}

type TrimCommand interface {
	WithTrim(context.Context, func(context.Context, TrimWrite) error) error
}

type TrimWrite interface {
	TrimBinding(context.Context) error
	DeleteDeliverable(context.Context) error
	Finalize(context.Context) (json.RawMessage, error)
}
