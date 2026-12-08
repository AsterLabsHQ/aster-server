package workitemkit

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
)

// ProjectEventResource identifies the audited resource for a project event.
type ProjectEventResource struct {
	Type     string
	ID       string
	Revision int64
}

// RecordRolesChangedEventData carries work_item.roles_changed event payload
// along with the pre-update record snapshot needed for follower/cross-space fan-out.
type RecordRolesChangedEventData struct {
	RoleIDs []string `json:"roleIds"`
	Before  *Record  `json:"-"`
}

// CrossSpaceStatusAudit carries the verified cross-space status sync job proof
// for system-attributed work_item.status_changed / work_item.archived events.
type CrossSpaceStatusAudit struct {
	Tx             *sql.Tx
	TenantID       string
	ProjectID      string
	JobID          string
	RecordID       string
	RecordRevision int64
	FromStatus     string
	ToStatus       string
	ArchivedAt     time.Time
	CauseProjectID string
	CauseRunID     string
}

// ProjectEventWriter appends project-scoped audit and outbox events (and
// triggers transaction-bound follower / mention notification side effects) inside
// the caller's write transaction until eventkit owns project events.
type ProjectEventWriter interface {
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error
}

// ProjectEventWriterWithChanges extends ProjectEventWriter with private field
// history changes and optional cross-space sync job audit attribution.
type ProjectEventWriterWithChanges interface {
	ProjectEventWriter
	AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string,
		resource ProjectEventResource, data any, changes []RecordHistoryChange, syncAudit *CrossSpaceStatusAudit) error
}

// ProjectEventWriterFunc adapts a function to ProjectEventWriter.
type ProjectEventWriterFunc func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error

func (fn ProjectEventWriterFunc) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error {
	return fn(ctx, tx, actor, projectID, eventType, resource, data)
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
// plan deliverable publication and detail-tree query paths.
type LinkCollaborators struct {
	// RequireDeliverableLinkPublication enforces plan deliverable publication
	// permissions when linking or unlinking records attached to a live plan.
	RequireDeliverableLinkPublication func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin bool, configRevision int64, link Link) error
	// QueryDetailTree executes tree-mode detail related view queries inside the
	// caller's read-only snapshot.
	QueryDetailTree func(ctx context.Context, tx *sql.Tx, actor Actor, input DetailTreeQueryInput) (RecordTreePage, error)
}
