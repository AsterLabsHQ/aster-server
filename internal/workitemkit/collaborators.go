package workitemkit

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/definitionkit/configmodel"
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

// RecordValuesUpdateInput carries a transaction-bound work-item field adjustment
// delegated to legacy records.go until the workitem core state machine moves into
// domain/workitem.
type RecordValuesUpdateInput struct {
	ProjectID      string
	Admin          bool
	ConfigRevision int64
	RecordID       string
	RecordRevision int64
	Values         map[string]json.RawMessage
	DryRun         bool
}

// DetailTreeQueryInput carries the resolved detail-tree query parameters executed
// inside the caller's read-only transaction.
type DetailTreeQueryInput struct {
	ProjectID      string
	Admin          bool
	ConfigRevision int64
	AnchorID       string
	AnchorTypeID   string
	FormID         string
	AnchorRevision WorkItemRevision
	View           configmodel.ProjectDetailRelatedView
	Config         configmodel.ProjectDefinition
	Query          RecordTreeQuery
}

// LinkCollaborators provides narrow transaction-bound hooks into unextracted
// work-item core, plan deliverable publication, and detail-tree query paths
// until Batch 8 moves the workitem core state machine into domain/workitem.
type LinkCollaborators struct {
	// UpdateRecordValues executes normalizeRecordUpdate + updateRecordInTransaction
	// for local related-view attach field adjustments (dryRun=true for preview or
	// adjustable candidate search, dryRun=false for confirm).
	UpdateRecordValues func(ctx context.Context, tx *sql.Tx, actor Actor, input RecordValuesUpdateInput) error
	// RequireDeliverableLinkPublication enforces plan deliverable publication
	// permissions when linking or unlinking records attached to a live plan.
	RequireDeliverableLinkPublication func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin bool, configRevision int64, link Link) error
	// QueryDetailTree executes tree-mode detail related view queries inside the
	// caller's read-only snapshot.
	QueryDetailTree func(ctx context.Context, tx *sql.Tx, actor Actor, input DetailTreeQueryInput) (RecordTreePage, error)
}
