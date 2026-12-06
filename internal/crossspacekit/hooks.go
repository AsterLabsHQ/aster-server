package crossspacekit

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type EventResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Revision int64  `json:"revision,omitempty"`
}

type EventActor struct {
	Kind                string `json:"kind"`
	MemberID            string `json:"memberId,omitempty"`
	AppID               string `json:"applicationId,omitempty"`
	InstallationID      string `json:"installationId,omitempty"`
	AutomationRunID     string `json:"automationRunId,omitempty"`
	CrossSpaceSyncJobID string `json:"crossSpaceSyncJobId,omitempty"`
	WorkItemTypeReuseID string `json:"workItemTypeReuseId,omitempty"`
}

type Event struct {
	EventID                    string              `json:"event_id"`
	Type                       string              `json:"type"`
	SchemaVersion              int                 `json:"schema_version"`
	OccurredAt                 time.Time           `json:"occurred_at"`
	TenantID                   string              `json:"tenant_id"`
	ProjectID                  string              `json:"project_id"`
	Actor                      EventActor          `json:"actor"`
	Resource                   EventResource       `json:"resource"`
	Data                       any                 `json:"data"`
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
