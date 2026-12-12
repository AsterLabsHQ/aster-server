package api

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/app/command/projectevents"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/notification"
)

type projectEventWriter struct {
	service *projectevents.Service
	hooks   crossspacecontract.Hooks
}

func newProjectEvents(hooks crossspacecontract.Hooks) projectEventWriter {
	return projectEventWriter{service: projectevents.New(notification.Writer()), hooks: hooks}
}

func (w projectEventWriter) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor,
	projectID, eventType string, resource workitemcontract.ProjectEventResource, data any,
) error {
	return w.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (w projectEventWriter) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor,
	projectID, eventType string, resource workitemcontract.ProjectEventResource, data any,
	changes []workitemcontract.RecordHistoryChange, audit workitemcontract.CrossSpaceEventAudit,
) error {
	if w.hooks.OnProjectEvent != nil && crossspacecontract.HooksFrom(ctx).OnProjectEvent == nil {
		ctx = crossspacecontract.WithHooks(ctx, w.hooks)
	}
	return w.service.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, changes, audit)
}

func (w projectEventWriter) appendPlanningEvent(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor,
	projectID, eventType, resourceType, resourceID string, revision int64, details any,
) error {
	return w.AppendProjectEvent(ctx, tx, workitemcontract.Actor{
		Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID, SystemTenantID: actor.SystemTenantID,
	}, projectID, eventType, workitemcontract.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
}
