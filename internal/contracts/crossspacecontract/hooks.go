package crossspacecontract

import (
	"context"
	"database/sql"
	"encoding/json"
	"ones.local/backend/internal/kernel/events"
)

type Event struct {
	events.ProjectEvent
	ChangedRoleIDs             []string            `json:"-"`
	PreviousRoleAssignments    map[string][]string `json:"-"`
	HasPreviousRoleAssignments bool                `json:"-"`
}

// EventFieldChange captures the field identity and kind needed by cross-space producers.
type EventFieldChange struct {
	Field   string
	FieldID string
}

// Hooks runs cross-space event and command handlers in the caller's transaction.
type Hooks struct {
	OnProjectEvent func(context.Context, *sql.Tx, Event, json.RawMessage, []EventFieldChange) error
	Writer         Writer
}

// Writer applies cross-space commands using the caller's transaction.
type Writer struct {
	ReplaceFieldBindings func(context.Context, *sql.Tx, Actor, string, ProjectCrossSpaceFieldBindings) error
	WriteInitialLinks    func(context.Context, *sql.Tx, Actor, InitialLinksInput) error
}

const ReviewIssuesOpenCode = "target_review_issues_open"

type ReviewGate struct {
	Present                      bool
	RecordID, WorkflowID, NodeID string
	Attempt                      int
}

type hooksKey struct{}

func WithHooks(ctx context.Context, hooks Hooks) context.Context {
	return context.WithValue(ctx, hooksKey{}, hooks)
}

func HooksFrom(ctx context.Context) Hooks {
	hooks, _ := ctx.Value(hooksKey{}).(Hooks)
	return hooks
}
