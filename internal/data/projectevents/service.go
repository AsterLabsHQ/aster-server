// Package projectevents coordinates audited project events with transaction-bound consumers.
package projectevents

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	projecteventsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/projectevents"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

type Service struct {
	agents        *agent.Service
	notifications notificationtx.Writer
}

func New(notifications notificationtx.Writer) *Service {
	return &Service{notifications: notifications, agents: agent.NewService(nil).WithNotifications(notifications)}
}

// AppendProjectEvent records an event with the authority already verified by the command.
func (s *Service) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string,
	resource workitemmodel.ProjectEventResource, data any,
) error {
	return s.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

// AppendProjectEventWithChanges records the private audit and sealed customer
// event before handing it to domain consumers in the same transaction.
func (s *Service) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string,
	resource workitemmodel.ProjectEventResource, data any, changes []workitemmodel.RecordHistoryChange, syncAudit workitemtx.CrossSpaceEventAudit,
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
	event, snapshot, err := outbox.WriteProjectEventTx(ctx, tx, input)
	if err != nil {
		return err
	}
	change, err := projecteventsbiz.AgentChange(actor.Subject, input, event)
	if err != nil {
		return err
	}
	// Even an indirect addition can end the existing agent's sole assignment.
	if len(change.Added)+len(change.Removed) > 0 || change.Deleted || event.Type == eventmodel.RecordAssigneesChangedEvent {
		if err := s.agents.ApplyWorkItemEventTx(ctx, tx, change); err != nil {
			return err
		}
	}
	notifications, exists := notificationtx.WriterFrom(ctx)
	if !exists {
		notifications = s.notifications
	}
	header := notificationmodel.NotificationEvent{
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

func runCrossSpaceHook(ctx context.Context, tx *sql.Tx, event eventmodel.ProjectEvent,
	snapshot json.RawMessage, changes []workitemmodel.RecordHistoryChange,
) error {
	hook := crossspacetx.HooksFrom(ctx).OnProjectEvent
	if hook == nil {
		return nil
	}
	input := crossspacemodel.Event{ProjectEvent: event}
	if event.Type == eventmodel.RecordRolesChangedEvent {
		input.ChangedRoleIDs, input.PreviousRoleAssignments, input.HasPreviousRoleAssignments = workitemmodel.RoleChangeEventPayload(event.Data)
	}
	fields := make([]crossspacemodel.EventFieldChange, 0, len(changes))
	for _, change := range changes {
		fields = append(fields, crossspacemodel.EventFieldChange{Field: change.Field, FieldID: change.FieldID})
	}
	return hook(ctx, tx, input, snapshot, fields)
}
