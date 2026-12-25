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
func WriteProjectEventTx(ctx context.Context, tx *sql.Tx, input eventmodel.ProjectEventWrite) (eventmodel.ProjectEvent, json.RawMessage, error) {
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
	snapshot, err := snapshotCustomerEvent(ctx, tx, event, payload)
	if err != nil {
		return eventmodel.ProjectEvent{}, nil, err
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

func snapshotCustomerEvent(ctx context.Context, tx *sql.Tx, event eventmodel.ProjectEvent, payload []byte) (json.RawMessage, error) {
	if !eventmodel.Supports(event.Type) {
		return nil, nil
	}
	projected, err := eventmodel.ProjectSubscriptionEvent(payload)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return nil, err
	}
	var snapshot []byte
	if eventmodel.IsRecordRecycleEvent(event.Type) {
		err := tx.QueryRowContext(ctx, `SELECT project_customer_record_recycle_event($1, $2, $3, $4::jsonb, true)`,
			event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
		return snapshot, err
	}
	switch event.Type {
	case "work_item.created", "work_item.updated", "work_item.status_changed", eventmodel.RecordAssigneesChangedEvent,
		eventmodel.RecordRolesChangedEvent, eventmodel.RecordBusinessLineChangedEvent, eventmodel.RecordTypeChangedEvent,
		eventmodel.RecordTerminatedEvent, eventmodel.RecordResumedEvent, eventmodel.RecordFrozenEvent, eventmodel.RecordUnfrozenEvent:
		// project_customer_event returns this function's result for these events, but
		// PostgreSQL plans its three wrappers again on every call.
		err := tx.QueryRowContext(ctx, `SELECT project_customer_work_item_event($1, $2, $3, $4::jsonb)`,
			event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
		return snapshot, err
	}
	err = tx.QueryRowContext(ctx, `SELECT project_customer_event($1, $2, $3, $4::jsonb)`,
		event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
	return snapshot, err
}
