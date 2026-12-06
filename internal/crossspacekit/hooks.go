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
	EventID       string        `json:"event_id"`
	Type          string        `json:"type"`
	SchemaVersion int           `json:"schema_version"`
	OccurredAt    time.Time     `json:"occurred_at"`
	TenantID      string        `json:"tenant_id"`
	ProjectID     string        `json:"project_id"`
	Actor         EventActor    `json:"actor"`
	Resource      EventResource `json:"resource"`
	Data          any           `json:"data"`
}

// EventFieldChange captures the field identity and kind needed by cross-space producers.
type EventFieldChange struct {
	Field   string
	FieldID string
}

// Hooks handles cross-space work triggered by a committed-in-the-same-transaction project event.
type Hooks struct {
	OnProjectEvent func(context.Context, *sql.Tx, Event, json.RawMessage, []EventFieldChange) error
}

// Writer applies cross-space commands using the caller's transaction.
type Writer struct {
	ReplaceFieldBindings func(context.Context, *sql.Tx, Actor, string, ProjectCrossSpaceFieldBindings) error
}
