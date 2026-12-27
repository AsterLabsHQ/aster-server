package workitem

import (
	"context"
	"database/sql"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// DetailReader keeps form and value projection in the same snapshot as the query.
type DetailReader func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (workitemmodel.Record, []workitemmodel.RecordFormField, error)

// CardScope contains the project role and visible revisions proved by the query in tx.
type CardScope struct {
	Subject        authz.Subject
	ProjectID      string
	ConfigRevision int64
	Admin, Editor  bool
	Revisions      map[string]workitemmodel.WorkItemRevision
	GroupIDs       []string
}

type CardActions struct {
	Capabilities      workitemmodel.RecordCapabilityItem
	TransitionTargets workitemmodel.RecordTransitionTargetItem
}

type CardReader func(ctx context.Context, tx *sql.Tx, scope CardScope, ids []string) (map[string]CardActions, error)

// NotificationIntentReader binds member notification action-token verification
// to the read-only notification checks in the transaction.
type NotificationIntentReader struct {
	Seed           func(ctx context.Context, tx *sql.Tx, subject authz.Subject, notificationID, projectID, recordID string) ([]byte, error)
	CheckCandidate func(ctx context.Context, tx *sql.Tx, subject authz.Subject, notificationID, projectID, recordID, nodeID string, attempt int) error
}

// CrossSpaceEventAudit attests an already-applied cross-space write for
// transaction-bound project event emission. It grants no write authority.
type CrossSpaceEventAudit interface {
	SyncJobID() string
	Matches(tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string, resource workitemmodel.ProjectEventResource, data any, changes []workitemmodel.RecordHistoryChange, cause workitemmodel.AutomationCause) bool
}

// CrossSpaceStatusAudit carries the verified cross-space status sync job proof
// for system-attributed work_item.status_changed / work_item.archived events.
type CrossSpaceStatusAudit struct {
	Tx               *sql.Tx
	TenantID         string
	ProjectID        string
	JobID            string
	RecordID         string
	RecordRevision   int64
	FromStatus       string
	ToStatus         string
	ToStatusCategory string
	ArchivedAt       time.Time
	CauseProjectID   string
	CauseRunID       string
}

// SyncJobID returns the verified cross-space sync job identifier.
func (a *CrossSpaceStatusAudit) SyncJobID() string { return a.JobID }

// Matches verifies that a system-attributed status or archive event matches this audit receipt.
func (a *CrossSpaceStatusAudit) Matches(tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string, resource workitemmodel.ProjectEventResource,
	data any, changes []workitemmodel.RecordHistoryChange, cause workitemmodel.AutomationCause,
) bool {
	if a == nil || tx == nil || a.Tx != tx || a.JobID == "" || a.TenantID == "" || !actor.IsSystem() || actor.SystemTenantID != a.TenantID ||
		cause.ProjectID != a.CauseProjectID || cause.RunID != a.CauseRunID ||
		a.ProjectID != projectID || resource.Type != "work_item" || resource.ID != a.RecordID ||
		resource.Revision != a.RecordRevision || resource.Revision < 1 || len(changes) != 0 {
		return false
	}
	switch eventType {
	case "work_item.status_changed":
		edge, ok := data.(map[string]any)
		if !ok || edge["previousStatus"] != a.FromStatus || edge["status"] != a.ToStatus {
			return false
		}
		if a.ToStatusCategory == "" {
			return len(edge) == 2
		}
		return len(edge) == 3 && edge["statusCategory"] == a.ToStatusCategory
	case "work_item.archived":
		archive, ok := data.(map[string]time.Time)
		return ok && len(archive) == 1 && !a.ArchivedAt.IsZero() && archive["archivedAt"].Equal(a.ArchivedAt)
	default:
		return false
	}
}

// ProjectEventWriter appends project-scoped audit and outbox events (and
// triggers transaction-bound follower / mention notification side effects) inside
// the caller's write transaction when recording project events.
type ProjectEventWriter interface {
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string, resource workitemmodel.ProjectEventResource, data any) error
}

// EventRecords holds only the command's unprojected rows for this publication.
// Never retain these across commands, writes or savepoints.
type EventRecords struct {
	Record, Related event.RecordFacts
	ReviewNode      event.NodeFact
	Binding         event.ReviewFacts
}

// EventDetails carries the private history, attribution and command rows
// that accompany a work item event in the producing transaction.
type EventDetails struct {
	Changes []workitemmodel.RecordHistoryChange
	Audit   CrossSpaceEventAudit
	Records EventRecords
}

type RecordEventWriter func(context.Context, *sql.Tx, workitemmodel.Actor, string, string,
	workitemmodel.ProjectEventResource, any, EventDetails) error

// LinkCollaborators provides narrow transaction-bound hooks into unextracted
// plan deliverable publication and detail-tree query paths.
type LinkCollaborators struct {
	// RequireDeliverableLinkPublication enforces plan deliverable publication
	// permissions when linking or unlinking records attached to a live plan.
	RequireDeliverableLinkPublication func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin bool, configRevision int64, link workitemmodel.Link) error
	// QueryDetailTree executes tree-mode detail related view queries inside the
	// caller's read-only snapshot.
	QueryDetailTree func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, input workitemmodel.DetailTreeQueryInput) (workitemmodel.RecordTreePage, error)
}
