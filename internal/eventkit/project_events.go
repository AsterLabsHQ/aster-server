package eventkit

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"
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

// WriteProjectEventTx seals the customer snapshot and records the internal event
// and audit entry in the caller's transaction.
func WriteProjectEventTx(ctx context.Context, tx *sql.Tx, input ProjectEventWrite) (ProjectEvent, json.RawMessage, error) {
	event := ProjectEvent{
		EventID: uuid.NewString(), Type: input.Type, SchemaVersion: 1, OccurredAt: time.Now().UTC().Truncate(time.Microsecond),
		TenantID: input.TenantID, ProjectID: input.ProjectID, Actor: input.Actor, Resource: input.Resource, Data: input.Data,
	}
	details, err := json.Marshal(event.Data)
	if err != nil {
		return ProjectEvent{}, nil, err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return ProjectEvent{}, nil, err
	}
	snapshot, err := snapshotCustomerEvent(ctx, tx, event, payload)
	if err != nil {
		return ProjectEvent{}, nil, err
	}
	err = AppendProjectAuditAndOutboxTx(ctx, tx, ProjectAuditAndOutboxEntry{
		EventID: event.EventID, TenantID: event.TenantID, ProjectID: event.ProjectID,
		ActorMemberID: event.Actor.MemberID, ActorApplicationID: event.Actor.AppID, ActorInstallationID: event.Actor.InstallationID,
		ActorAutomationRunID: event.Actor.AutomationRunID, ActorCrossSpaceSyncJobID: event.Actor.CrossSpaceSyncJobID,
		ActorWorkItemTypeReuseID:    event.Actor.WorkItemTypeReuseID,
		CausedByAutomationProjectID: input.CausedByAutomationProjectID, CausedByAutomationRunID: input.CausedByAutomationRunID,
		RequestID: input.RequestID, EventType: event.Type, SchemaVersion: event.SchemaVersion,
		ResourceType: event.Resource.Type, ResourceID: event.Resource.ID, ResourceRevision: event.Resource.Revision,
		Details: details, PrivateChanges: input.PrivateChanges, Payload: payload, CustomerPayload: snapshot, OccurredAt: event.OccurredAt,
	})
	if err != nil {
		return ProjectEvent{}, nil, err
	}
	return event, snapshot, nil
}

func snapshotCustomerEvent(ctx context.Context, tx *sql.Tx, event ProjectEvent, payload []byte) (json.RawMessage, error) {
	if !Supports(event.Type) {
		return nil, nil
	}
	projected, err := ProjectSubscriptionEvent(payload)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return nil, err
	}
	var snapshot []byte
	if IsRecordRecycleEvent(event.Type) {
		err := tx.QueryRowContext(ctx, `SELECT project_customer_record_recycle_event($1, $2, $3, $4::jsonb, true)`,
			event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
		return snapshot, err
	}
	err = tx.QueryRowContext(ctx, `SELECT project_customer_event($1, $2, $3, $4::jsonb)`,
		event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
	return snapshot, err
}
