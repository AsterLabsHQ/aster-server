package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/workitemkit"
)

type eventResource = crossspacekit.EventResource
type eventActor = crossspacekit.EventActor

func principalEventActor(principal Principal) eventActor {
	if principal.IsApplication() {
		return eventActor{Kind: "application", AppID: principal.AppID, InstallationID: principal.InstallationID}
	}
	return eventActor{Kind: "member", MemberID: principal.MemberID}
}

type eventEnvelope = crossspacekit.Event

func recordResource(record Record) eventResource {
	return eventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
}

func appendEvent(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string, resource eventResource, data any) error {
	return appendEventWithChanges(ctx, tx, principal, projectID, eventType, resource, data, nil)
}

func appendEventWithChanges(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string, resource eventResource, data any, changes []RecordHistoryChange) error {
	return appendProjectEventWithChanges(ctx, tx, principal, projectID, eventType, resource, data, changes, nil)
}

// AppendDefinitionProjectEventTx appends a project-scoped audit and outbox event
// inside the caller's write transaction until eventkit owns project events.
func AppendDefinitionProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return appendEvent(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data)
}

func appendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, data any, changes []RecordHistoryChange, syncAudit workitemkit.CrossSpaceEventAudit,
) error {
	cause := automationCauseFrom(ctx, tx, principal.TenantID)
	if syncAudit != nil {
		workItemActor, err := workItemActorFromPrincipal(principal)
		if err != nil {
			return err
		}
		if !syncAudit.Matches(tx, workItemActor, projectID, eventType,
			workitemkit.ProjectEventResource{Type: resource.Type, ID: resource.ID, Revision: resource.Revision},
			data, changes, workitemkit.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}) {
			return errors.New("cross-space audit outside applied job scope")
		}
	}
	requestID := principal.RequestID
	actor, requestID, err := projectEventAttribution(ctx, tx, principal, projectID, eventType, resource, requestID)
	if err != nil {
		return err
	}
	actor, requestID, err = nodeStartEventAttribution(ctx, tx, principal, projectID, eventType, resource, data, actor, requestID)
	if err != nil {
		return err
	}
	actor, requestID, err = workitemkit.DeliverableNodeEventAttribution(ctx, tx, principal.TenantID, principal.MemberID, principal.IsApplication(), projectID, eventType,
		workitemkit.ProjectEventResource{Type: resource.Type, ID: resource.ID, Revision: resource.Revision}, data, actor, requestID)
	if err != nil {
		return err
	}
	if execution := automationExecutionForActor(ctx, principal); execution != nil {
		command := automationActionFrom(ctx, principal)
		if command == nil || !automationCommandMatchesProject(command, tx, principal, projectID) || command.DryRun || command.RunID == "" ||
			actor.Kind != "application" {
			return automationAuthorityUnavailable()
		}
		actor.AutomationRunID = command.RunID
		if requestID == "" {
			requestID = command.RunID
		}
	}
	event := eventEnvelope{
		EventID: uuid.NewString(), Type: eventType, SchemaVersion: 1, OccurredAt: time.Now().UTC().Truncate(time.Microsecond),
		TenantID: principal.TenantID, ProjectID: projectID, Actor: actor, Resource: resource, Data: data,
	}
	if syncAudit != nil {
		requestID = syncAudit.SyncJobID()
		event.Actor = eventActor{Kind: "system", CrossSpaceSyncJobID: requestID}
	}
	details, err := json.Marshal(data)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	publicPayload, err := snapshotCustomerEvent(ctx, tx, event, payload)
	if err != nil {
		return err
	}
	var privateChanges json.RawMessage
	if len(changes) > 0 {
		encoded, err := json.Marshal(changes)
		if err != nil {
			return err
		}
		privateChanges = encoded
	}
	if err := eventkit.AppendProjectAuditAndOutboxTx(ctx, tx, eventkit.ProjectAuditAndOutboxEntry{
		EventID:                     event.EventID,
		TenantID:                    event.TenantID,
		ProjectID:                   event.ProjectID,
		ActorMemberID:               event.Actor.MemberID,
		ActorApplicationID:          event.Actor.AppID,
		ActorInstallationID:         event.Actor.InstallationID,
		ActorAutomationRunID:        event.Actor.AutomationRunID,
		ActorCrossSpaceSyncJobID:    event.Actor.CrossSpaceSyncJobID,
		ActorWorkItemTypeReuseID:    event.Actor.WorkItemTypeReuseID,
		CausedByAutomationProjectID: cause.ProjectID,
		CausedByAutomationRunID:     cause.RunID,
		RequestID:                   requestID,
		EventType:                   event.Type,
		SchemaVersion:               event.SchemaVersion,
		ResourceType:                resource.Type,
		ResourceID:                  resource.ID,
		ResourceRevision:            resource.Revision,
		Details:                     details,
		PrivateChanges:              privateChanges,
		Payload:                     payload,
		CustomerPayload:             publicPayload,
		OccurredAt:                  event.OccurredAt,
	}); err != nil {
		return err
	}
	if err := appendFollowerNotificationsForEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := appendCommentMentionNotificationsForEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := appendReviewIssueNotificationsForEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := appendRecordImportCompletedNotification(ctx, tx, event); err != nil {
		return err
	}
	if hook := crossspacekit.HooksFrom(ctx).OnProjectEvent; hook != nil {
		if event.Type == recordRolesChangedEvent {
			roleIDs, previousRoles, hasPrevious := roleChangeEventPayload(event.Data)
			event.ChangedRoleIDs = roleIDs
			if hasPrevious {
				event.HasPreviousRoleAssignments = true
				event.PreviousRoleAssignments = previousRoles
			}
		}
		fields := make([]crossspacekit.EventFieldChange, 0, len(changes))
		for _, change := range changes {
			fields = append(fields, crossspacekit.EventFieldChange{Field: change.Field, FieldID: change.FieldID})
		}
		return hook(ctx, tx, event, publicPayload, fields)
	}
	return nil
}

func snapshotCustomerEvent(ctx context.Context, tx *sql.Tx, event eventEnvelope, payload []byte) (json.RawMessage, error) {
	if !eventkit.Supports(event.Type) {
		return nil, nil
	}
	projected, err := eventkit.ProjectSubscriptionEvent(payload)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return nil, err
	}
	var snapshot []byte
	projector := `SELECT project_customer_event($1, $2, $3, $4::jsonb)`
	if eventkit.IsRecordRecycleEvent(event.Type) {
		projector = `SELECT project_customer_record_recycle_event($1, $2, $3, $4::jsonb, true)`
	}
	err = tx.QueryRowContext(ctx, projector,
		event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
	if err != nil || snapshot == nil {
		return nil, err
	}
	return snapshot, nil
}

func (s *Store) writeProjectWithTenantGuard(ctx context.Context, principal Principal, projectID, applicationScope string, guardTenant bool, fn func(*sql.Tx, int64) error) error {
	return s.writeProjectWithTenantGuardOptions(ctx, principal, projectID, applicationScope, guardTenant, nil, fn)
}

func (s *Store) writeProjectWithTenantGuardOptions(ctx context.Context, principal Principal, projectID, applicationScope string,
	guardTenant bool, options *sql.TxOptions, fn func(*sql.Tx, int64) error,
) error {
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guardTenant {
		if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
			return err
		}
	}
	revision, err := projectRevisionForScope(ctx, tx, principal, projectID, applicationScope, true)
	if err != nil {
		return err
	}
	if revision == 0 {
		return conflict("project_unpublished", "项目配置尚未发布")
	}
	if err := fn(tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}
