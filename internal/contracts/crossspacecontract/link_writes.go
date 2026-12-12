package crossspacecontract

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/platform/errs"
)

const (
	LinkOutbound = "outbound"
	LinkInbound  = "inbound"
)

type CrossSpaceRecordLink struct {
	ID              string                   `json:"id"`
	RelationID      string                   `json:"relationId"`
	SourceProjectID string                   `json:"sourceProjectId"`
	SourceRecordID  string                   `json:"sourceRecordId"`
	TargetProjectID string                   `json:"targetProjectId"`
	TargetRecordID  string                   `json:"targetRecordId"`
	Direction       string                   `json:"direction"`
	Record          CrossSpaceRecordEndpoint `json:"record"`
}

type CreateCrossSpaceRecordLinkInput struct {
	RelationID      string                      `json:"relationId,omitempty"`
	TargetProjectID string                      `json:"targetProjectId"`
	TargetRecordID  string                      `json:"targetRecordId"`
	Field           *CrossSpaceFieldLinkGuard   `json:"field,omitempty"`
	View            *CrossSpaceRelatedViewGuard `json:"view,omitempty"`
}

type CrossSpaceFieldLinkGuard struct {
	FieldID                                 string `json:"fieldId"`
	ExpectedConfigRevision                  int64  `json:"expectedConfigRevision"`
	ExpectedCrossSpaceFieldBindingsRevision int64  `json:"expectedCrossSpaceFieldBindingsRevision"`
}

func (field CrossSpaceFieldLinkGuard) Validate() error {
	if !ValidIdentifier(field.FieldID) {
		return errs.Invalid("invalid_cross_space_field", "请选择有效的跨空间关联字段")
	}
	if field.ExpectedConfigRevision < 1 || field.ExpectedCrossSpaceFieldBindingsRevision < 0 {
		return errs.Invalid("invalid_revision", "请选择有效的项目配置和跨空间关联字段绑定修订号")
	}
	return nil
}

type LinkEvent struct {
	RelationID      string `json:"relationId"`
	SourceProjectID string `json:"sourceProjectId"`
	SourceRecordID  string `json:"sourceRecordId"`
	TargetProjectID string `json:"targetProjectId"`
	TargetRecordID  string `json:"targetRecordId"`
}

const MaxRelatedViewAttachTargets = 20

type RelatedViewAttachTarget struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type RelatedViewAttachPreview struct {
	PreviewHash string                         `json:"previewHash"`
	Items       []RelatedViewAttachPreviewItem `json:"items"`
}

type RelatedViewAttachPreviewItem struct {
	RelatedViewAttachTarget
	Title            string                       `json:"title"`
	Revision         string                       `json:"revision"`
	InternalRevision int64                        `json:"-"`
	ConfigRevision   int64                        `json:"configRevision"`
	Changes          []RelatedViewFieldAdjustment `json:"changes"`
}

type RelatedViewFieldAdjustment struct {
	FieldID     string          `json:"fieldId"`
	FieldName   string          `json:"fieldName"`
	Before      json.RawMessage `json:"before"`
	After       json.RawMessage `json:"after"`
	BeforeLabel string          `json:"beforeLabel,omitempty"`
	AfterLabel  string          `json:"afterLabel,omitempty"`
}

// LinkRecord is the cross-space projection of a work item after its access has been checked.
type LinkRecord struct {
	CrossSpaceRecordEndpoint
	FlowKey        string
	BusinessLineID string
	DraftValues    []byte
	DraftPathLinks []byte
	TypeDisabled   bool
}

func (record LinkRecord) Matches(endpoint CrossSpaceRelationEndpoint) bool {
	return record.SpaceID == endpoint.SpaceID && record.ProjectID == endpoint.ProjectID && record.TypeID == endpoint.TypeID &&
		(len(endpoint.WorkflowIDs) == 0 || slices.Contains(endpoint.WorkflowIDs, record.FlowKey))
}

// InitialLinksInput carries the edges and optional view relation revision of a just-created work item.
type InitialLinksInput struct {
	ProjectID                    string
	RecordID                     string
	Links                        []CreateCrossSpaceRecordLinkInput
	ViewRelationID               string
	ExpectedViewRelationRevision int64
}

// LinkFieldAdjustment binds the work-item write to the authorization and revision used for its preview.
type LinkFieldAdjustment struct {
	Item  RelatedViewAttachPreviewItem
	Apply func(context.Context) error
}

// CandidateScopeEvaluator checks the two relation endpoints and any prospective field patch.
type CandidateScopeEvaluator func(context.Context, *sql.Tx, string, string, LinkRecord, LinkRecord, bool, string, []byte) (bool, error)

// LinkWriteCollaborators operates on work item, project, and event facts in the caller's transaction.
type LinkWriteCollaborators struct {
	LockWriteProjects         func(ctx context.Context, tx *sql.Tx, actor Actor, projects []string) (map[string]int64, error)
	RequireWorkItemWriteScope func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) error
	RequireWorkItemReadScope  func(ctx context.Context, tx *sql.Tx, actor Actor) error
	ReadProjectConfigRevision func(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (int64, error)
	RequireVisibleWorkItem    func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string) error
	LoadWritableWorkItem      func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, fresh bool) (LinkRecord, error)
	ResolveWriteView          func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, guard CrossSpaceRelatedViewGuard) (LinkView, error)
	RequireWorkItemFilter     func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, filter *CrossSpaceRelatedViewFilter) error
	RequireViewWriteFilter    func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, viewID string, targets []RelatedViewAttachTarget) error
	PlanFieldAdjustment       func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, revision int64, filter *CrossSpaceRelatedViewFilter) (LinkFieldAdjustment, error)
	AppendLinkEvent           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, linkID string, data LinkEvent) error
}

// LinkCursorScope binds a cross-space continuation to its caller, coordinates and versions.
func LinkCursorScope(actor Actor, projectID, recordID, relationID, search string, revisions ...string) string {
	data, _ := json.Marshal(append([]string{"cross_space_record_links", actor.TenantID, actor.MemberID,
		actor.AppID, actor.InstallationID, projectID, recordID, relationID, search}, revisions...))
	return CursorChecksum(data)
}

// RelatedViewAttachPreviewHash hashes the exact attachment scope and adjustments shown to the caller.
func RelatedViewAttachPreviewHash(actor Actor, projectID, recordID string, guard any, items []RelatedViewAttachPreviewItem) string {
	scope := LinkCursorScope(actor, projectID, recordID, "", "", "related_view_attach_preview")
	data, _ := json.Marshal([]any{scope, guard, items})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
