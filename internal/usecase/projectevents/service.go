// Package projectevents coordinates audited project events with transaction-bound consumers.
package projectevents

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/workitemkit"
)

type Service struct {
	agents        *agent.Service
	notifications notificationkit.Writer
}

func New(notifications notificationkit.Writer) *Service {
	return &Service{notifications: notifications, agents: agent.NewService(nil).WithNotifications(notifications)}
}

// AppendProjectEvent records an event with the authority already verified by the command.
func (s *Service) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string,
	resource workitemkit.ProjectEventResource, data any,
) error {
	return s.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

// AppendProjectEventWithChanges records the private audit and sealed customer
// event before handing it to domain consumers in the same transaction.
func (s *Service) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string,
	resource workitemkit.ProjectEventResource, data any, changes []workitemkit.RecordHistoryChange, syncAudit workitemkit.CrossSpaceEventAudit,
) error {
	input, err := authorizeAttribution(ctx, tx, actor, projectID, eventType, resource, data, changes, syncAudit)
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		input.PrivateChanges, err = json.Marshal(changes)
		if err != nil {
			return err
		}
	}
	event, snapshot, err := eventkit.WriteProjectEventTx(ctx, tx, input)
	if err != nil {
		return err
	}
	if workitemkit.IsToolWrite(ctx) {
		if err := agent.AttributeToolEventTx(ctx, tx, input.RequestID, event); err != nil {
			return err
		}
	} else {
		change, err := agentChange(actor.Subject, input, event)
		if err != nil {
			return err
		}
		// Even an indirect addition can end the existing agent's sole assignment.
		if len(change.Added)+len(change.Removed) > 0 || change.Deleted || event.Type == eventkit.RecordAssigneesChangedEvent {
			if err := s.agents.ApplyWorkItemEventTx(ctx, tx, change); err != nil {
				return err
			}
		}
	}
	notifications, exists := notificationkit.WriterFrom(ctx)
	if !exists {
		notifications = s.notifications
	}
	header := notificationkit.NotificationEvent{
		ID: event.EventID, Type: event.Type, TenantID: event.TenantID, ProjectID: event.ProjectID,
		ActorMemberID: event.Actor.MemberID, OccurredAt: event.OccurredAt,
	}
	if err := workitem.AppendEventNotificationsTx(ctx, tx, notifications, header, event); err != nil {
		return err
	}
	if err := importexport.AppendCompletionNotificationTx(ctx, tx, notifications, header, event); err != nil {
		return err
	}
	if workitemkit.IsToolWrite(ctx) {
		return nil
	}
	return runCrossSpaceHook(ctx, tx, event, snapshot, changes)
}

func runCrossSpaceHook(ctx context.Context, tx *sql.Tx, event eventkit.ProjectEvent,
	snapshot json.RawMessage, changes []workitemkit.RecordHistoryChange,
) error {
	hook := crossspacekit.HooksFrom(ctx).OnProjectEvent
	if hook == nil {
		return nil
	}
	input := crossspacekit.Event{ProjectEvent: event}
	if event.Type == eventkit.RecordRolesChangedEvent {
		input.ChangedRoleIDs, input.PreviousRoleAssignments, input.HasPreviousRoleAssignments = workitemkit.RoleChangeEventPayload(event.Data)
	}
	fields := make([]crossspacekit.EventFieldChange, 0, len(changes))
	for _, change := range changes {
		fields = append(fields, crossspacekit.EventFieldChange{Field: change.Field, FieldID: change.FieldID})
	}
	return hook(ctx, tx, input, snapshot, fields)
}
