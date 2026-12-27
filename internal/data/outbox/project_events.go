package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// WriteProjectEventTx seals the customer snapshot and records the internal event
// and audit entry in the caller's transaction.
func WriteProjectEventTx(ctx context.Context, tx *sql.Tx, input eventmodel.ProjectEventWrite, facts eventmodel.CustomerFacts) (eventmodel.ProjectEvent, json.RawMessage, error) {
	event := eventmodel.ProjectEvent{
		EventID: uuid.NewString(), Type: input.Type, SchemaVersion: 1, OccurredAt: time.Now().UTC().Truncate(time.Microsecond),
		TenantID: input.TenantID, ProjectID: input.ProjectID, Actor: input.Actor, Resource: input.Resource, Data: input.Data,
	}
	details, err := json.Marshal(event.Data)
	if err != nil {
		return eventmodel.ProjectEvent{}, nil, err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return eventmodel.ProjectEvent{}, nil, err
	}
	var snapshot json.RawMessage
	if eventmodel.Supports(event.Type) {
		public, err := eventmodel.CustomerSnapshot(payload, facts)
		if err != nil {
			return eventmodel.ProjectEvent{}, nil, err
		}
		if public != nil {
			snapshot, err = json.Marshal(public)
			if err != nil {
				return eventmodel.ProjectEvent{}, nil, err
			}
		}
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
		return eventmodel.ProjectEvent{}, nil, err
	}
	return event, snapshot, nil
}
