// Package events connects project event writers to transaction-scoped hooks.
package events

import (
	"context"
	"database/sql"

	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// Writer propagates the caller's cross-space hooks before appending a project event.
type Writer struct {
	service *projectevents.Service
	hooks   crossspacetx.Hooks
}

func NewWriter(hooks crossspacetx.Hooks, service *projectevents.Service) Writer {
	return Writer{service: service, hooks: hooks}
}

func (w Writer) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor,
	projectID, eventType string, resource workitemmodel.ProjectEventResource, data any,
) error {
	return w.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (w Writer) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor,
	projectID, eventType string, resource workitemmodel.ProjectEventResource, data any,
	changes []workitemmodel.RecordHistoryChange, audit workitemtx.CrossSpaceEventAudit,
) error {
	if w.hooks.OnProjectEvent != nil && crossspacetx.HooksFrom(ctx).OnProjectEvent == nil {
		ctx = crossspacetx.WithHooks(ctx, w.hooks)
	}
	return w.service.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, changes, audit)
}

func (w Writer) AppendPlanningEvent(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor,
	projectID, eventType, resourceType, resourceID string, revision int64, details any,
) error {
	return w.AppendProjectEvent(ctx, tx, workitemmodel.Actor{
		Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID, SystemTenantID: actor.SystemTenantID,
	}, projectID, eventType, workitemmodel.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
}
