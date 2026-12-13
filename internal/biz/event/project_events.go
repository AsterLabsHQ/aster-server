package event

import (
	"encoding/json"
	"time"
)

type ProjectEventResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Revision int64  `json:"revision,omitempty"`
}

type ProjectEventActor struct {
	Kind                string `json:"kind"`
	MemberID            string `json:"memberId,omitempty"`
	AppID               string `json:"applicationId,omitempty"`
	InstallationID      string `json:"installationId,omitempty"`
	AutomationRunID     string `json:"automationRunId,omitempty"`
	CrossSpaceSyncJobID string `json:"crossSpaceSyncJobId,omitempty"`
	WorkItemTypeReuseID string `json:"workItemTypeReuseId,omitempty"`
}

// ProjectEvent is the internal envelope paired with the audit entry.
type ProjectEvent struct {
	EventID       string               `json:"event_id"`
	Type          string               `json:"type"`
	SchemaVersion int                  `json:"schema_version"`
	OccurredAt    time.Time            `json:"occurred_at"`
	TenantID      string               `json:"tenant_id"`
	ProjectID     string               `json:"project_id"`
	Actor         ProjectEventActor    `json:"actor"`
	Resource      ProjectEventResource `json:"resource"`
	Data          any                  `json:"data"`
}

// ProjectEventWrite carries already-verified authority and the private audit data.
type ProjectEventWrite struct {
	TenantID, ProjectID, Type   string
	RequestID                   string
	Actor                       ProjectEventActor
	Resource                    ProjectEventResource
	Data                        any
	PrivateChanges              json.RawMessage
	CausedByAutomationProjectID string
	CausedByAutomationRunID     string
}
