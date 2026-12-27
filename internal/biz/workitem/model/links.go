package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// WorkItemRevision compares the current work item facts the caller can read.
// The locked database row revision remains a separate internal precondition.
type WorkItemRevision string

// Valid reports whether revision is a canonical lowercase 64-hex SHA-256 token.
func (revision WorkItemRevision) Valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

// Link identifies a directed relationship edge between two work items in one project.
type Link struct {
	RelationID string `json:"relationId"`
	SourceID   string `json:"sourceId"`
	TargetID   string `json:"targetId"`
}

// LinkEvent carries the checked endpoints to publication. Only the directed
// edge belongs to the audit and outbox payloads.
type LinkEvent struct {
	Link
	Definition     configmodel.Relation `json:"-"`
	Source, Target event.RecordFacts    `json:"-"`
}

// CreateLinkInput carries the directed edge to create.
type CreateLinkInput = Link

// CreateRecordInitialLink specifies an initial link created alongside a new work item.
type CreateRecordInitialLink struct {
	RelationID             string           `json:"relationId"`
	Direction              string           `json:"direction"`
	RecordID               string           `json:"recordId"`
	ViewID                 string           `json:"viewId,omitempty"`
	SourceID               string           `json:"sourceId,omitempty"`
	ExpectedFormID         string           `json:"expectedFormId,omitempty"`
	ExpectedAnchorRevision WorkItemRevision `json:"expectedAnchorRevision,omitempty"`
}

// RecordFormWorkflow summarizes an available workflow option for record creation.
type RecordFormWorkflow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ReplaceLinkInput replaces an existing single-valued link atomically.
type ReplaceLinkInput struct {
	Direction              string `json:"direction"`
	AnchorID               string `json:"anchorId"`
	PreviousID             string `json:"previousId"`
	PreviousRelationID     string `json:"previousRelationId,omitempty"`
	ReplacementID          string `json:"replacementId"`
	ExpectedConfigRevision int64  `json:"expectedConfigRevision"`
}

// RecordLinkEndpoint summarizes the counterpart work item on a record link.
type RecordLinkEndpoint = crossspacemodel.RecordLinkEndpoint

// RecordLinkViewColumn describes one projected column in a single-source link view.
type RecordLinkViewColumn = crossspacemodel.RecordLinkViewColumn

// RecordLinkViewField describes the field metadata for a projected link view column.
type RecordLinkViewField = crossspacemodel.RecordLinkViewField

// RecordLinkQueryInput filters and paginates record links for an anchor work item.
type RecordLinkQueryInput struct {
	RelationID string
	Direction  string
	ViewID     string
	SourceID   string
	Limit      int
	Cursor     string
}

// RecordLinkItem pairs one link edge with its direction and counterpart summary.
type RecordLinkItem struct {
	Link
	Direction string             `json:"direction"`
	Record    RecordLinkEndpoint `json:"record"`
}

// RecordLinkPage is one cursor-paginated page of work-item links.
type RecordLinkPage struct {
	Items          []RecordLinkItem       `json:"items"`
	ConfigRevision int64                  `json:"configRevision"`
	NextCursor     string                 `json:"nextCursor,omitempty"`
	ViewColumns    []RecordLinkViewColumn `json:"viewColumns,omitempty"`
	SourceID       string                 `json:"sourceId,omitempty"`
}

// RecordLinkCandidateQuery filters link candidates for a local related view source.
type RecordLinkCandidateQuery struct {
	ViewID     string
	SourceID   string
	Search     string
	Adjustable bool
	Limit      int
	Cursor     string
}

// RecordLinkCandidate represents one eligible candidate work item to link.
type RecordLinkCandidate struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	RequiresAdjustment bool   `json:"requiresAdjustment,omitempty"`
}

// RecordLinkCandidatePage is one cursor-paginated page of link candidates.
type RecordLinkCandidatePage struct {
	Items                     []RecordLinkCandidate `json:"items"`
	ConfigRevision            int64                 `json:"configRevision"`
	NextCursor                string                `json:"nextCursor,omitempty"`
	SourceID                  string                `json:"sourceId"`
	FormID                    string                `json:"formId"`
	AnchorRevision            WorkItemRevision      `json:"anchorRevision"`
	AdjustmentSearchAvailable bool                  `json:"adjustmentSearchAvailable"`
}

// RecordLinkViewAttachGuard binds a local related-view attachment to the viewed revision state.
type RecordLinkViewAttachGuard struct {
	ViewID                 string           `json:"viewId"`
	SourceID               string           `json:"sourceId"`
	ExpectedConfigRevision int64            `json:"expectedConfigRevision"`
	ExpectedFormID         string           `json:"expectedFormId"`
	ExpectedAnchorRevision WorkItemRevision `json:"expectedAnchorRevision"`
}

// CreateRecordLinkFromViewInput links one target work item from a configured local related view.
type CreateRecordLinkFromViewInput struct {
	ViewID                 string           `json:"viewId"`
	SourceID               string           `json:"sourceId"`
	RecordID               string           `json:"recordId"`
	ExpectedConfigRevision int64            `json:"expectedConfigRevision"`
	ExpectedFormID         string           `json:"expectedFormId"`
	ExpectedAnchorRevision WorkItemRevision `json:"expectedAnchorRevision"`
}

// RecordLinkViewCreateOptions describes the creatable counterpart type, workflows, and initial link.
type RecordLinkViewCreateOptions struct {
	TypeID                 string                  `json:"typeId"`
	Workflows              []RecordFormWorkflow    `json:"workflows"`
	DefaultWorkflowID      string                  `json:"defaultWorkflowId,omitempty"`
	ExpectedConfigRevision int64                   `json:"expectedConfigRevision"`
	InitialLink            CreateRecordInitialLink `json:"initialLink"`
}

const MaxRelatedViewAttachTargets = crossspacemodel.MaxRelatedViewAttachTargets

type (
	RelatedViewAttachTarget      = crossspacemodel.RelatedViewAttachTarget
	RelatedViewAttachPreview     = crossspacemodel.RelatedViewAttachPreview
	RelatedViewAttachPreviewItem = crossspacemodel.RelatedViewAttachPreviewItem
	RelatedViewFieldAdjustment   = crossspacemodel.RelatedViewFieldAdjustment
	RecordQueryFilter            = viewsmodel.RecordQueryFilter
	RecordRelatedViewOperations  = viewsmodel.RecordRelatedViewOperations
	RecordRelatedViewSettings    = viewsmodel.RecordRelatedViewSettings
)

// RecordRelatedViewColumn describes one visible column in a detail related view.
type RecordRelatedViewColumn struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Position  int    `json:"position"`
	FieldKind string `json:"fieldKind,omitempty"`
}

// RecordRelatedViewItem represents one related work item row in a detail related view.
type RecordRelatedViewItem struct {
	ProjectID     string                     `json:"projectId"`
	ProjectName   string                     `json:"projectName"`
	RecordID      string                     `json:"recordId"`
	TypeID        string                     `json:"typeId"`
	TypeName      string                     `json:"typeName"`
	Title         string                     `json:"title"`
	Status        string                     `json:"status"`
	StatusLabel   string                     `json:"statusLabel,omitempty"`
	Revision      WorkItemRevision           `json:"revision"`
	SourceIDs     []string                   `json:"sourceIds"`
	Values        map[string]json.RawMessage `json:"values"`
	DisplayValues map[string]string          `json:"displayValues,omitempty"`
	GroupKey      *string                    `json:"groupKey,omitempty"`
	GroupLabel    string                     `json:"groupLabel,omitempty"`
}

// RecordTreeQuery carries pagination, expansion, and search parameters for a detail tree view.
type RecordTreeQuery struct {
	Limit       int    `json:"limit,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	ParentID    string `json:"parentId,omitempty"`
	ParentLevel int    `json:"parentLevel,omitempty"`
	ExpandDepth int    `json:"expandDepth,omitempty"`
	Search      string `json:"search,omitempty"`
}

// WorkItemQuerySnapshot is the compact authorized work-item snapshot returned inside tree rows.
type WorkItemQuerySnapshot struct {
	ID                    string                     `json:"id"`
	DisplayCode           string                     `json:"displayCode,omitempty"`
	TypeID                string                     `json:"typeId"`
	BusinessLineID        string                     `json:"businessLineId,omitempty"`
	Title                 string                     `json:"title"`
	Status                string                     `json:"status"`
	Values                map[string]json.RawMessage `json:"values"`
	AssigneeIDs           []string                   `json:"assigneeIds"`
	CreatedAt             time.Time                  `json:"createdAt"`
	CanEdit               bool                       `json:"canEdit"`
	HasNewWorkflowVersion *bool                      `json:"hasNewWorkflowVersion,omitempty"`
	Schedule              *Schedule                  `json:"schedule,omitempty"`
	StatusName            string                     `json:"statusName,omitempty"`
	StatusCategory        string                     `json:"statusCategory,omitempty"`
	StatusColor           string                     `json:"statusColor,omitempty"`
	Revision              WorkItemRevision           `json:"revision"`
}

// RecordTreeRow is one positioned work item inside a detail tree response.
type RecordTreeRow struct {
	Record      WorkItemQuerySnapshot `json:"record"`
	ProjectID   string                `json:"projectId"`
	Level       int                   `json:"level"`
	ParentID    string                `json:"parentId,omitempty"`
	ChildCount  int64                 `json:"childCount"`
	HasChildren bool                  `json:"hasChildren"`
	Context     bool                  `json:"context"`
	ChildCursor string                `json:"childCursor,omitempty"`
}

// RecordTreePage is one page of hierarchical work-item rows returned by a detail tree view.
type RecordTreePage struct {
	Rows           []RecordTreeRow `json:"rows"`
	NextCursor     string          `json:"nextCursor,omitempty"`
	Truncated      bool            `json:"truncated"`
	ConfigRevision int64           `json:"configRevision"`
	ViewRevision   string          `json:"viewRevision,omitempty"`
}

// RecordRelatedViewPage is one page of a configured detail related view (list or tree mode).
type RecordRelatedViewPage struct {
	Name             string                    `json:"name"`
	Tree             *RecordTreePage           `json:"tree,omitempty"`
	Items            []RecordRelatedViewItem   `json:"items"`
	Columns          []RecordRelatedViewColumn `json:"columns"`
	OperationColumns []RecordRelatedViewColumn `json:"operationColumns,omitempty"`
	FormID           string                    `json:"formId"`
	AnchorRevision   WorkItemRevision          `json:"anchorRevision"`
	ConfigRevision   int64                     `json:"configRevision"`
	DefaultsApplied  bool                      `json:"defaultsApplied,omitempty"`
	SettingsApplied  bool                      `json:"settingsApplied,omitempty"`
	SettingsRevision int64                     `json:"settingsRevision,omitempty"`
	NextCursor       string                    `json:"nextCursor,omitempty"`
}

// RecordRelatedViewQuery carries list operations or tree parameters for querying a detail related view.
type RecordRelatedViewQuery struct {
	RecordPageQuery
	ParentID         string             `json:"parentId,omitempty"`
	ParentLevel      int                `json:"parentLevel,omitempty"`
	ExpandDepth      int                `json:"expandDepth,omitempty"`
	Search           string             `json:"search,omitempty"`
	Filter           *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID     string             `json:"sortColumnId,omitempty"`
	SortDirection    string             `json:"sortDirection,omitempty"`
	GroupColumnID    string             `json:"groupColumnId,omitempty"`
	SkipViewDefaults bool               `json:"skipViewDefaults,omitempty"`
}
