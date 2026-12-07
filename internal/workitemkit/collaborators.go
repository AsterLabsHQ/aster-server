package workitemkit

import (
	"context"
	"database/sql"
)

// ProjectEventResource identifies the audited resource for a project event.
type ProjectEventResource struct {
	Type     string
	ID       string
	Revision int64
}

// ProjectEventWriter appends project-scoped audit and outbox events (and
// triggers transaction-bound follower / mention notifications) inside the
// caller's write transaction until eventkit owns project events.
type ProjectEventWriter interface {
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error
}

// ProjectEventWriterFunc adapts a function to ProjectEventWriter.
type ProjectEventWriterFunc func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error

func (fn ProjectEventWriterFunc) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error {
	return fn(ctx, tx, actor, projectID, eventType, resource, data)
}
