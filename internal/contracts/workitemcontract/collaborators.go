package workitemcontract

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/kernel/events"
)

// NotificationIntentReader binds member notification action-token verification
// directly to domain/notification's read-only transaction checks.
type NotificationIntentReader struct {
	Seed           func(ctx context.Context, tx *sql.Tx, subject authz.Subject, notificationID, projectID, recordID string) ([]byte, error)
	CheckCandidate func(ctx context.Context, tx *sql.Tx, subject authz.Subject, notificationID, projectID, recordID, nodeID string, attempt int) error
}

// CrossSpaceEventAudit attests an already-applied cross-space write for
// transaction-bound project event emission. It grants no write authority.
type CrossSpaceEventAudit interface {
	SyncJobID() string
	Matches(tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any, changes []RecordHistoryChange, cause AutomationCause) bool
}

// ProjectEventResource identifies the audited resource for a project event.
type ProjectEventResource = events.ProjectEventResource

// RecordRolesChangedEventData carries work_item.roles_changed event payload
// along with the pre-update record snapshot needed for follower/cross-space fan-out.
type RecordRolesChangedEventData struct {
	RoleIDs []string `json:"roleIds"`
	Before  *Record  `json:"-"`
}

// RoleChangeEventPayload returns changed roles and any pre-update assignments
// shared by work-item notification and cross-space event consumers.
func RoleChangeEventPayload(data any) (roleIDs []string, previous map[string][]string, hasPrevious bool) {
	switch fields := data.(type) {
	case RecordRolesChangedEventData:
		if fields.Before != nil {
			return fields.RoleIDs, fields.Before.RoleAssignments, true
		}
		return fields.RoleIDs, nil, false
	case map[string][]string:
		return fields["roleIds"], nil, false
	case map[string]any:
		if ids, ok := fields["roleIds"].([]string); ok {
			return ids, nil, false
		}
	}
	return nil, nil, false
}

// RecordReviewIssueEventData carries work_item.review_issue_raised event payload
// shared across domain/workitem, domain/review, and event notification fan-out.
type RecordReviewIssueEventData struct {
	WorkflowID    string `json:"workflowId"`
	NodeID        string `json:"nodeId"`
	IssueRecordID string `json:"issueRecordId"`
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

// SyncJobID returns the verified cross-space sync job identifier.
func (a *CrossSpaceStatusAudit) SyncJobID() string { return a.JobID }

// Matches verifies that a system-attributed status or archive event matches this audit receipt.
func (a *CrossSpaceStatusAudit) Matches(tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource,
	data any, changes []RecordHistoryChange, cause AutomationCause,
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
		return ok && len(edge) == 2 && edge["previousStatus"] == a.FromStatus && edge["status"] == a.ToStatus
	case "work_item.archived":
		archive, ok := data.(map[string]time.Time)
		return ok && len(archive) == 1 && !a.ArchivedAt.IsZero() && archive["archivedAt"].Equal(a.ArchivedAt)
	default:
		return false
	}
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
		resource ProjectEventResource, data any, changes []RecordHistoryChange, syncAudit CrossSpaceEventAudit) error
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
