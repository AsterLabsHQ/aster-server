// Package projectevents coordinates audited project events with transaction-bound consumers.
package projectevents

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/events"
)

type Service struct {
	agents        *agent.Service
	notifications notificationcontract.Writer
}

func New(notifications notificationcontract.Writer) *Service {
	return &Service{notifications: notifications, agents: agent.NewService(nil).WithNotifications(notifications)}
}

// AppendProjectEvent records an event with the authority already verified by the command.
func (s *Service) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor, projectID, eventType string,
	resource workitemcontract.ProjectEventResource, data any,
) error {
	return s.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

// AppendProjectEventWithChanges records the private audit and sealed customer
// event before handing it to domain consumers in the same transaction.
func (s *Service) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor, projectID, eventType string,
	resource workitemcontract.ProjectEventResource, data any, changes []workitemcontract.RecordHistoryChange, syncAudit workitemcontract.CrossSpaceEventAudit,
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
	event, snapshot, err := events.WriteProjectEventTx(ctx, tx, input)
	if err != nil {
		return err
	}
	change, err := agentChange(actor.Subject, input, event)
	if err != nil {
		return err
	}
	// Even an indirect addition can end the existing agent's sole assignment.
	if len(change.Added)+len(change.Removed) > 0 || change.Deleted || event.Type == events.RecordAssigneesChangedEvent {
		if err := s.agents.ApplyWorkItemEventTx(ctx, tx, change); err != nil {
			return err
		}
	}
	notifications, exists := notificationcontract.WriterFrom(ctx)
	if !exists {
		notifications = s.notifications
	}
	header := notificationcontract.NotificationEvent{
		ID: event.EventID, Type: event.Type, TenantID: event.TenantID, ProjectID: event.ProjectID,
		ActorMemberID: event.Actor.MemberID, OccurredAt: event.OccurredAt,
	}
	if err := workitem.AppendEventNotificationsTx(ctx, tx, notifications, header, event); err != nil {
		return err
	}
	if err := importexport.AppendCompletionNotificationTx(ctx, tx, notifications, header, event); err != nil {
		return err
	}
	return runCrossSpaceHook(ctx, tx, event, snapshot, changes)
}

func runCrossSpaceHook(ctx context.Context, tx *sql.Tx, event events.ProjectEvent,
	snapshot json.RawMessage, changes []workitemcontract.RecordHistoryChange,
) error {
	hook := crossspacecontract.HooksFrom(ctx).OnProjectEvent
	if hook == nil {
		return nil
	}
	input := crossspacecontract.Event{ProjectEvent: event}
	if event.Type == events.RecordRolesChangedEvent {
		input.ChangedRoleIDs, input.PreviousRoleAssignments, input.HasPreviousRoleAssignments = workitemcontract.RoleChangeEventPayload(event.Data)
	}
	fields := make([]crossspacecontract.EventFieldChange, 0, len(changes))
	for _, change := range changes {
		fields = append(fields, crossspacecontract.EventFieldChange{Field: change.Field, FieldID: change.FieldID})
	}
	return hook(ctx, tx, input, snapshot, fields)
}
