package api

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/usecase/projectevents"
	"ones.local/backend/internal/workitemkit"
)

type projectEventWriter struct {
	service *projectevents.Service
	hooks   crossspacekit.Hooks
}

func newProjectEvents(hooks crossspacekit.Hooks) projectEventWriter {
	return projectEventWriter{service: projectevents.New(notification.Writer()), hooks: hooks}
}

func (w projectEventWriter) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor,
	projectID, eventType string, resource workitemkit.ProjectEventResource, data any,
) error {
	return w.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (w projectEventWriter) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor,
	projectID, eventType string, resource workitemkit.ProjectEventResource, data any,
	changes []workitemkit.RecordHistoryChange, audit workitemkit.CrossSpaceEventAudit,
) error {
	if w.hooks.OnProjectEvent != nil && crossspacekit.HooksFrom(ctx).OnProjectEvent == nil {
		ctx = crossspacekit.WithHooks(ctx, w.hooks)
	}
	return w.service.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, changes, audit)
}

func (w projectEventWriter) appendPlanningEvent(ctx context.Context, tx *sql.Tx, actor planningkit.Actor,
	projectID, eventType, resourceType, resourceID string, revision int64, details any,
) error {
	return w.AppendProjectEvent(ctx, tx, workitemkit.Actor{
		Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID, SystemTenantID: actor.SystemTenantID,
	}, projectID, eventType, workitemkit.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
}
