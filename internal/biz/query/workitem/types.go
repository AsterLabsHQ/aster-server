package workitem

import (
	"context"
	"encoding/json"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxCrossRecordProjects              = 200
	MaxCrossProjectRecordSources        = 200
	MaxCrossProjectRecordFieldMappings  = 32
	MaxCrossProjectRecordOptionMappings = 80
	MaxCrossProjectRecordTypeMappings   = 80

	FormatCSV       = "csv"
	FormatXLSX      = "xlsx"
	ContentTypeCSV  = "text/csv; charset=utf-8"
	ContentTypeXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

	ScopeWorkItemsRead  = "work_items:read"
	ScopeWorkItemsWrite = "work_items:write"

	RecordQueryCreatedDesc = "created_desc"
	RecordQueryCreatedAsc  = "created_asc"
	RecordQueryTitleAsc    = "title_asc"
	RecordQueryTitleDesc   = "title_desc"

	MaxBusinessLines     = 2000
	MaxBusinessLineDepth = 32

	MaxFormulaQueryCandidates = 2000
	MaxFormulaQueryBytes      = 16 << 20
	maxRollupHopRecords       = 10000
	maxFormulaDecimals        = 24
	maxFormulaNumberBits      = 4096
	maxFormulaTextBytes       = 32768

	MaxRecordExportRows  = 5000
	MaxRecordExportBytes = 10 << 20
	RecordExportPageSize = 50

	MaxBackgroundExportRows  = 50000
	MaxBackgroundExportBytes = 50 << 20
	BackgroundExportPageSize = 100

	RecordImportSheet = "工作项导入"

	ColID                  = "__id"
	ColCode                = "__code"
	ColTitle               = "__title"
	ColType                = "__type"
	ColStatus              = "__status"
	ColParent              = "__parent"
	ColAssignees           = "__assignees"
	ColSchedule            = "__schedule"
	RelationColPrefix      = "__relation."
	RelationReversePrefix  = "__relation_reverse."
	CrossSpaceColPrefix    = "__cross_space."
	ViewScopeFixed         = "fixed"
	ProjectViewModeTree    = "tree"
	FormulaFieldKind       = "formula"
	attachmentFieldKind    = "attachment"
	compoundFieldKind      = "compound"
	ParticipantsVisibility = "participants"
	rollupCount            = "count"
	rollupSum              = "sum"
	rollupStatusCount      = "status_counts"
	rollupChildrenHop      = "children"
	rollupDescendantsHop   = "descendants"
	rollupReverse          = "reverse"
	maxRichTextBytes       = 32 * 1024
)

var ConfigIdentifier = validate.ConfigIdentifierPattern

// Caller identifies the authenticated principal executing a work-item query or export.
type Caller = viewsquery.Caller

// MemberCaller wraps a member subject for work-item read queries.
func MemberCaller(subject authz.Subject) Caller {
	return viewsquery.MemberCaller(subject)
}

// InstallationCaller wraps an application installation subject and the SHA-256
// digest of its presented bearer credential.
func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return viewsquery.InstallationCaller(subject, tokenDigest)
}

// Shared query criteria and revision types aligned with internal/biz/query/views.
type (
	BusinessLineFilter      = viewsquery.BusinessLineFilter
	RecordQueryFilter       = viewsquery.RecordQueryFilter
	RecordFormulaSort       = viewsquery.RecordFormulaSort
	RecordFieldSort         = viewsquery.RecordFieldSort
	ProjectViewReadRevision = viewsquery.ProjectViewReadRevision
	WorkItemRevision        = viewsquery.WorkItemRevision
)

// Windowed reports whether the query reads rows by their position.
func (input RecordQueryInput) Windowed() bool { return input.Offset != nil || input.PositionOf != "" }

// RecordGroupBy names the field or the built-in property that forms the groups.
type RecordGroupBy struct {
	FieldID  string `json:"fieldId,omitempty"`
	Property string `json:"property,omitempty"`
}

// RecordGroupInput groups the records of a query.
type RecordGroupInput struct {
	Query      *RecordQueryInput `json:"query,omitempty"`
	GroupBy    RecordGroupBy     `json:"groupBy"`
	SwimlaneBy *RecordGroupBy    `json:"swimlaneBy,omitempty"`
	// Search keeps the groups of a tags field whose tag contains this text.
	Search string `json:"search,omitempty"`
	// Limit returns the first groups only. Without it, too many groups are an error.
	Limit    int                 `json:"limit,omitempty"`
	Windows  []RecordGroupWindow `json:"windows,omitempty"`
	FieldIDs *[]string           `json:"fieldIds,omitempty"`
}

type RecordGroupWindow struct {
	StatusID string  `json:"statusId"`
	LaneKey  *string `json:"laneKey,omitempty"`
	Offset   int     `json:"offset,omitempty"`
	Limit    int     `json:"limit"`
}

type RecordGroupPage struct {
	StatusID string            `json:"statusId"`
	LaneKey  *string           `json:"laneKey,omitempty"`
	Offset   int               `json:"offset"`
	Count    int64             `json:"count"`
	Items    []RecordGroupCard `json:"items"`
}

type RecordGroupCard struct {
	Record            RecordQueryItem                          `json:"record"`
	Capabilities      workitemmodel.RecordCapabilityItem       `json:"capabilities"`
	TransitionTargets workitemmodel.RecordTransitionTargetItem `json:"transitionTargets"`
}

// RecordGroup is the size of one group. The key is absent for records without a value.
type RecordGroup struct {
	Key   *string `json:"key,omitempty"`
	Count int64   `json:"count"`
	// The status of a group by status.
	StatusName     string `json:"statusName,omitempty"`
	StatusCategory string `json:"statusCategory,omitempty"`
	StatusColor    string `json:"statusColor,omitempty"`
}

type RecordGroupCell struct {
	StatusID string  `json:"statusId"`
	LaneKey  *string `json:"laneKey,omitempty"`
	Count    int64   `json:"count"`
}

type RecordColumnLimit struct {
	StatusID  string `json:"statusId"`
	Limit     int    `json:"limit"`
	Count     int64  `json:"count"`
	OverLimit bool   `json:"overLimit"`
}

// An unreadable lane value still contributes to its visible status column.
type RecordGroupResult struct {
	ConfigRevision int64                   `json:"configRevision"`
	ViewRevision   ProjectViewReadRevision `json:"viewRevision,omitempty"`
	Total          int64                   `json:"total"`
	Unreadable     int64                   `json:"unreadable"`
	Groups         []RecordGroup           `json:"groups"`
	HasMore        bool                    `json:"hasMore,omitempty"`
	Swimlanes      []RecordGroup           `json:"swimlanes,omitempty"`
	Cells          []RecordGroupCell       `json:"cells,omitempty"`
	ColumnLimits   []RecordColumnLimit     `json:"columnLimits,omitempty"`
	Windows        []RecordGroupPage       `json:"windows,omitempty"`
}

// RecordSelectionInput selects a range of the records of a query.
type RecordSelectionInput struct {
	Query  *RecordQueryInput `json:"query,omitempty"`
	Offset int               `json:"offset,omitempty"`
	Limit  int               `json:"limit,omitempty"`
}

// RecordSelection holds the selected records in query order.
type RecordSelection struct {
	ConfigRevision int64                   `json:"configRevision"`
	ViewRevision   ProjectViewReadRevision `json:"viewRevision,omitempty"`
	Total          int64                   `json:"total"`
	Items          []RecordSelectionItem   `json:"items"`
}

// RecordSelectionItem is what a batch command needs to know about a record.
type RecordSelectionItem struct {
	ID               string           `json:"id"`
	WorkItemRevision WorkItemRevision `json:"revision"`
}

// RecordChangeInput continues the change feed of a project. RecordIDs are the
// items that the caller shows and wants to check.
type RecordChangeInput struct {
	Cursor    string   `json:"cursor,omitempty"`
	RecordIDs []string `json:"recordIds,omitempty"`
}

// RecordChangePage lists changed items by their last change.
type RecordChangePage struct {
	Cursor         string                `json:"cursor"`
	HasMore        bool                  `json:"hasMore"`
	ConfigRevision int64                 `json:"configRevision"`
	Items          []RecordSelectionItem `json:"items"`
	// UnavailableIDs are the wanted items that the caller cannot read as active items.
	UnavailableIDs []string `json:"unavailableIds"`
}

// RecordQueryInput specifies filters, saved view, sorting, field projection, and pagination
// for single-project work-item list/query operations.
type RecordQueryInput struct {
	TypeIDs               []string            `json:"typeIds,omitempty"`
	StatusIDs             []string            `json:"statusIds,omitempty"`
	Search                string              `json:"search,omitempty"`
	DisplayCode           string              `json:"displayCode,omitempty"`
	AssigneeID            string              `json:"assigneeId,omitempty"`
	BusinessLineID        string              `json:"businessLineId,omitempty"`
	BusinessLineFilter    *BusinessLineFilter `json:"businessLineFilter,omitempty"`
	HasNewWorkflowVersion *bool               `json:"hasNewWorkflowVersion,omitempty"`
	ViewID                string              `json:"viewId,omitempty"`
	QuickFilterIDs        []string            `json:"quickFilterIds,omitempty"`
	Filter                *RecordQueryFilter  `json:"filter,omitempty"`
	FieldIDs              *[]string           `json:"fieldIds,omitempty"`
	Sort                  string              `json:"sort,omitempty"`
	FormulaSort           *RecordFormulaSort  `json:"formulaSort,omitempty"`
	FieldSorts            []RecordFieldSort   `json:"fieldSorts,omitempty"`
	IncludeTotal          bool                `json:"includeTotal,omitempty"`
	Offset                *int                `json:"offset,omitempty"`
	PositionOf            string              `json:"positionOf,omitempty"`
	Unassigned            bool                `json:"unassigned,omitempty"`
	Limit                 int                 `json:"limit,omitempty"`
	Cursor                string              `json:"cursor,omitempty"`
}

// RecordHierarchyParent identifies the visible hierarchy parent of a work item.
type RecordHierarchyParent struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	RelationID string `json:"relationId"`
}

// RecordQueryItem represents one authorized work item in a query page.
// Its JSON layout matches the public WorkItemQuerySnapshot HTTP contract directly.
type RecordQueryItem struct {
	ID                    string                        `json:"id"`
	Parent                *RecordHierarchyParent        `json:"parent,omitempty"`
	ChildCount            *int64                        `json:"childCount,omitempty"`
	DisplayCode           string                        `json:"displayCode,omitempty"`
	TypeID                string                        `json:"typeId"`
	SprintID              string                        `json:"sprintId,omitempty"`
	BusinessLineID        string                        `json:"businessLineId,omitempty"`
	Title                 string                        `json:"title"`
	Status                string                        `json:"status"`
	WorkItemRevision      WorkItemRevision              `json:"revision"`
	Revision              int64                         `json:"-"`
	Values                map[string]json.RawMessage    `json:"values"`
	AssigneeIDs           []string                      `json:"assigneeIds"`
	CreatedAt             time.Time                     `json:"createdAt"`
	CanEdit               bool                          `json:"canEdit"`
	HasNewWorkflowVersion *bool                         `json:"hasNewWorkflowVersion,omitempty"`
	Schedule              *viewsquery.Schedule          `json:"schedule,omitempty"`
	Termination           *viewsquery.RecordTermination `json:"termination,omitempty"`
	Freeze                *viewsquery.RecordFreeze      `json:"freeze,omitempty"`
	StatusName            string                        `json:"statusName,omitempty"`
	StatusCategory        string                        `json:"statusCategory,omitempty"`
	StatusColor           string                        `json:"statusColor,omitempty"`
}

// RecordQueryPage is one paginated single-project query response.
type RecordQueryPage struct {
	Items          []RecordQueryItem       `json:"items"`
	NextCursor     string                  `json:"nextCursor,omitempty"`
	ConfigRevision int64                   `json:"configRevision"`
	ViewRevision   ProjectViewReadRevision `json:"viewRevision,omitempty"`
	Total          *int64                  `json:"total,omitempty"`
	Position       *int64                  `json:"position,omitempty"`
}

// PortableFilter represents a cross-project field-key filter tree.
type PortableFilter struct {
	All           []PortableFilter `json:"all,omitempty"`
	Any           []PortableFilter `json:"any,omitempty"`
	FieldKey      string           `json:"fieldKey,omitempty"`
	FieldKind     string           `json:"fieldKind,omitempty"`
	Operator      string           `json:"operator,omitempty"`
	Value         json.RawMessage  `json:"value,omitempty"`
	AnchorFieldID string           `json:"anchorFieldId,omitempty"`
}

// CrossProjectRecordSort specifies cross-project scalar sorting by a shared field key.
type CrossProjectRecordSort struct {
	FieldKey  string `json:"fieldKey"`
	FieldKind string `json:"fieldKind"`
	Direction string `json:"direction"`
}

// Valid reports whether sort specifies a supported field key, scalar kind, and direction.
func (sort CrossProjectRecordSort) Valid() bool {
	if !ConfigIdentifier.MatchString(sort.FieldKey) || (sort.Direction != "asc" && sort.Direction != "desc") {
		return false
	}
	switch sort.FieldKind {
	case "text", "number", "percentage", "date", "boolean", "url":
		return true
	default:
		return false
	}
}

// CrossProjectRecordSharedCriteria narrows all queried projects using shared keys/labels.
type CrossProjectRecordSharedCriteria struct {
	TypeKeys []string        `json:"typeKeys,omitempty"`
	Search   string          `json:"search,omitempty"`
	Filter   *PortableFilter `json:"filter,omitempty"`
}

// CrossProjectRecordTypeQuery specifies per-type local query criteria within one project.
type CrossProjectRecordTypeQuery struct {
	TypeID string           `json:"typeId"`
	Query  RecordQueryInput `json:"query,omitzero"`
}

// CrossProjectRecordTypeMapping maps a shared type key to a project-local type key.
type CrossProjectRecordTypeMapping struct {
	TypeKey        string `json:"typeKey"`
	ProjectTypeKey string `json:"projectTypeKey"`
}

// CrossProjectRecordOptionMapping maps a shared option label to a project-local option label.
type CrossProjectRecordOptionMapping struct {
	Label        string `json:"label"`
	ProjectLabel string `json:"projectLabel"`
}

// CrossProjectRecordFieldMapping maps a shared field key (and optional choice labels) to a project-local field.
type CrossProjectRecordFieldMapping struct {
	FieldKey        string                            `json:"fieldKey"`
	ProjectFieldKey string                            `json:"projectFieldKey"`
	TypeKey         string                            `json:"typeKey,omitempty"`
	OptionMappings  []CrossProjectRecordOptionMapping `json:"optionMappings,omitempty"`
}

// CrossRecordProjectQuery configures one project participating in a cross-project query.
type CrossRecordProjectQuery struct {
	ProjectID     string                           `json:"projectId"`
	Query         RecordQueryInput                 `json:"query,omitzero"`
	TypeQueries   []CrossProjectRecordTypeQuery    `json:"typeQueries,omitempty"`
	FieldMappings []CrossProjectRecordFieldMapping `json:"fieldMappings,omitempty"`
	TypeMappings  []CrossProjectRecordTypeMapping  `json:"typeMappings,omitempty"`
}

// CrossProjectRecordQueryInput specifies a multi-project work-item query request.
type CrossProjectRecordQueryInput struct {
	Projects []CrossRecordProjectQuery         `json:"projects"`
	Shared   *CrossProjectRecordSharedCriteria `json:"shared,omitempty"`
	Sort     *CrossProjectRecordSort           `json:"sort,omitempty"`
	Limit    int                               `json:"limit,omitempty"`
	Cursor   string                            `json:"cursor,omitempty"`
}

// CrossProjectRecordQueryItem represents one authorized work item in a cross-project page.
type CrossProjectRecordQueryItem struct {
	ProjectID string `json:"projectId"`
	RecordQueryItem
}

// CrossRecordProjectRevision records a queried project's published configuration revision.
type CrossRecordProjectRevision struct {
	ProjectID      string `json:"projectId"`
	ConfigRevision int64  `json:"configRevision"`
}

// CrossProjectRecordQueryPage is one paginated cross-project query response.
type CrossProjectRecordQueryPage struct {
	Items            []CrossProjectRecordQueryItem `json:"items"`
	ProjectRevisions []CrossRecordProjectRevision  `json:"projectRevisions"`
	NextCursor       string                        `json:"nextCursor,omitempty"`
}

// RecordExportInput specifies a CSV or XLSX work-item export request.
type RecordExportInput struct {
	Query           *RecordQueryInput `json:"query,omitempty"`
	RecordIDs       []string          `json:"recordIds,omitempty"`
	Columns         []string          `json:"columns,omitempty"`
	OmitUnavailable bool              `json:"omitUnavailable,omitempty"`
	Format          string            `json:"format,omitempty"`
	Importable      bool              `json:"importable,omitempty"`
}

// RecordExportResult holds the rendered CSV or XLSX export attachment and count.
type RecordExportResult struct {
	CSV         []byte
	Content     []byte
	ContentType string
	Filename    string
	Count       int
}

// ExportProgress receives the rows written so far and the rows of the file.
type ExportProgress func(ctx context.Context, written, total int) error

// RecordExportFile is the file of a background export with what its owner
// could read when it was written.
type RecordExportFile struct {
	Content   []byte
	RecordIDs []string
	// Fields holds the exported fields and the fields that their formulas read.
	Fields []string
	// HiddenFields holds for each work item the fields among them that the owner
	// could not read, separated by commas.
	HiddenFields []string
}
