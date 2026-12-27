package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// MaxPanoramaSources bounds the number of (project, type) sources in a panorama
// view, cross-project chart, or metric board filter.
const MaxPanoramaSources = 200

type RecordPageQuery struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// MaxRecordFilterNodes counts the groups and conditions of a filter. Together with
// four levels it bounds the SQL that evaluates the filter for each row.
const MaxRecordFilterNodes = 64

// MaxViewQuickFilters and MaxViewQuickFilterNameRunes bound saved view quick filters.
const (
	MaxViewQuickFilters         = 10
	MaxViewQuickFilterNameRunes = 60
)

// ViewQuickFilter is one named saved filter toggle belonging to a project work-item view.
type ViewQuickFilter struct {
	ID     string             `json:"id"`
	Name   string             `json:"name"`
	Filter *RecordQueryFilter `json:"filter"`
}

const MaxBoardColumnLimits = 1000

type BoardSwimlaneBy struct {
	FieldID  string `json:"fieldId,omitempty"`
	Property string `json:"property,omitempty"`
}

// Valid checks the choice of dimension. The project resolves the field.
func (by BoardSwimlaneBy) Valid() bool {
	return by.FieldID != "" && by.Property == "" || by.FieldID == "" && by.Property == "assignee"
}

// ViewGroupBy names the field or the built-in property that a view groups or
// colors its items by.
type ViewGroupBy struct {
	FieldID  string `json:"fieldId,omitempty"`
	Property string `json:"property,omitempty"`
}

// Valid checks the choice of dimension. The project resolves the field.
func (by ViewGroupBy) Valid() bool {
	if by.FieldID != "" {
		return by.Property == ""
	}
	return by.Property == "status" || by.Property == "type" || by.Property == "assignee"
}

// Field returns the ID of the field, or an empty string for a built-in property.
func (by *ViewGroupBy) Field() string {
	if by == nil {
		return ""
	}
	return by.FieldID
}

type BoardColumnLimit struct {
	StatusID string `json:"statusId"`
	Limit    int    `json:"limit"`
}

type ProjectBoardViewSettings struct {
	SwimlaneBy   *BoardSwimlaneBy   `json:"swimlaneBy,omitempty"`
	ColumnLimits []BoardColumnLimit `json:"columnLimits,omitempty"`
}

func (board *ProjectBoardViewSettings) SwimlaneFieldID() string {
	if board == nil || board.SwimlaneBy == nil {
		return ""
	}
	return board.SwimlaneBy.FieldID
}

func (board *ProjectBoardViewSettings) HasLimits() bool {
	return board != nil && len(board.ColumnLimits) != 0
}

type RecordQueryFilter struct {
	All      []RecordQueryFilter `json:"all,omitempty"`
	Any      []RecordQueryFilter `json:"any,omitempty"`
	FieldID  string              `json:"fieldId,omitempty"`
	Operator string              `json:"operator,omitempty"`
	// Property names a built-in property in place of FieldID.
	Property string `json:"property,omitempty"`
	// Part compares only the start or the end of a date range field.
	Part          string          `json:"part,omitempty"`
	Value         json.RawMessage `json:"value,omitempty"`
	AnchorFieldID string          `json:"anchorFieldId,omitempty"`
	// These two depend on who asks and when. A query resolves them first.
	IncludeCurrentMember bool               `json:"includeCurrentMember,omitempty"`
	RelativeDate         *RelativeDateRange `json:"relativeDate,omitempty"`
}

// RelativeDateRange counts whole days, weeks or months from today and includes
// both ends. Weeks start on Monday.
type RelativeDateRange struct {
	Unit string `json:"unit"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

// RecordFieldSort is one ordering key: a custom field or a built-in property.
type RecordFieldSort struct {
	FieldID   string `json:"fieldId,omitempty"`
	Property  string `json:"property,omitempty"`
	Direction string `json:"direction"`
}

type RecordFormulaSort struct {
	FieldID   string `json:"fieldId"`
	Direction string `json:"direction"`
}

type BusinessLineFilter struct {
	LineIDs            []string `json:"lineIds,omitempty"`
	RoutingKeys        []string `json:"routingKeys,omitempty"`
	IncludeDescendants bool     `json:"includeDescendants,omitempty"`
	IncludeUnassigned  bool     `json:"includeUnassigned,omitempty"`
}

type ProjectTreeViewSettings struct {
	TreeID             string                 `json:"treeId"`
	Depth              int                    `json:"depth"`
	RootSort           string                 `json:"rootSort,omitempty"`
	Levels             []ProjectTreeViewLevel `json:"levels,omitempty"`
	HideEmptyAncestors bool                   `json:"hideEmptyAncestors,omitempty"`
}

type ProjectTreeViewLevel struct {
	Level       int                `json:"level"`
	Filter      *RecordQueryFilter `json:"filter,omitempty"`
	Sort        string             `json:"sort,omitempty"`
	FormulaSort *RecordFormulaSort `json:"formulaSort,omitempty"`
	Columns     *[]string          `json:"columns,omitempty"`
}

// Level returns the override configured for the 1-based tree depth level, or
// an empty level stub when none is configured.
func (settings ProjectTreeViewSettings) Level(number int) ProjectTreeViewLevel {
	for _, level := range settings.Levels {
		if level.Level == number {
			return level
		}
	}
	return ProjectTreeViewLevel{Level: number}
}

type ProjectViewScheduleSettings struct {
	Columns          *[]string                      `json:"columns,omitempty"`
	Levels           []ProjectViewScheduleLevel     `json:"levels,omitempty"`
	NodeFilter       *ProjectViewScheduleNodeFilter `json:"nodeFilter,omitempty"`
	ShowTasks        bool                           `json:"showTasks,omitempty"`
	ShowDependencies bool                           `json:"showDependencies,omitempty"`
	Layout           string                         `json:"layout,omitempty"`
	Calendar         *ProjectViewCalendarSettings   `json:"calendar,omitempty"`
	Zoom             string                         `json:"zoom,omitempty"`
	ColorBy          *ViewGroupBy                   `json:"colorBy,omitempty"`
}

// ProjectViewCalendarSettings names the date fields that place a work item on the
// calendar. Without it the calendar uses the schedule dates.
type ProjectViewCalendarSettings struct {
	StartFieldID string `json:"startFieldId"`
	EndFieldID   string `json:"endFieldId,omitempty"`
}

// FieldIDs returns the fields that the calendar reads.
func (settings *ProjectViewCalendarSettings) FieldIDs() []string {
	switch {
	case settings == nil:
		return nil
	case settings.EndFieldID == "":
		return []string{settings.StartFieldID}
	default:
		return []string{settings.StartFieldID, settings.EndFieldID}
	}
}

type ProjectViewScheduleLevel struct {
	Level   int       `json:"level"`
	Columns *[]string `json:"columns"`
}

type ProjectViewScheduleNodeFilter struct {
	ScheduleRequired *bool    `json:"scheduleRequired,omitempty"`
	Name             string   `json:"name,omitempty"`
	Statuses         []string `json:"statuses,omitempty"`
	AssigneeIDs      []string `json:"assigneeIds,omitempty"`
	Scheduled        *bool    `json:"scheduled,omitempty"`
}

// ColumnsForLevel returns the schedule columns configured for the given level.
func (settings ProjectViewScheduleSettings) ColumnsForLevel(level int) *[]string {
	if level == 1 {
		return settings.Columns
	}
	for _, override := range settings.Levels {
		if override.Level == level {
			return override.Columns
		}
	}
	return nil
}

// Assignees returns the node filter assignee IDs when configured.
func (settings *ProjectViewScheduleSettings) Assignees() []string {
	if settings == nil || settings.NodeFilter == nil {
		return nil
	}
	return settings.NodeFilter.AssigneeIDs
}

type ProjectViewSettingsRevision string

// ProjectViewLifecycleRevision is an actor-bound precondition for an active or
// deleted view. Only complete project administrators and private owners get it.
type ProjectViewLifecycleRevision string

// ProjectViewMembershipRevision binds one caller's editable fixed membership.
type ProjectViewMembershipRevision string

func ValidProjectViewSettingsRevision(revision ProjectViewSettingsRevision) bool {
	if len(revision) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(string(revision))
	return err == nil && hex.EncodeToString(decoded) == string(revision)
}

func ValidProjectViewLifecycleRevision(revision ProjectViewLifecycleRevision) bool {
	return ValidProjectViewSettingsRevision(ProjectViewSettingsRevision(revision))
}

func ValidProjectViewMembershipRevision(revision ProjectViewMembershipRevision) bool {
	return ValidProjectViewSettingsRevision(ProjectViewSettingsRevision(revision))
}

type ViewAccessSettings struct {
	Mode        string                 `json:"mode"`
	Grants      []ViewAccessGrant      `json:"grants"`
	GroupGrants []ViewAccessGroupGrant `json:"groupGrants,omitzero"`
}

type ViewAccessInput struct {
	ViewAccessSettings
	Revision int64 `json:"revision"`
}

type ViewAccessGrant struct {
	MemberID string `json:"memberId"`
	Role     string `json:"role"`
}

type ViewAccessGroupGrant struct {
	GroupID string `json:"groupId"`
	Role    string `json:"role"`
}

type ViewInput struct {
	Name               string                       `json:"name"`
	Visibility         string                       `json:"visibility"`
	CriteriaAudience   string                       `json:"criteriaAudience,omitempty"`
	Scope              string                       `json:"scope,omitempty"`
	TypeID             string                       `json:"typeId,omitempty"`
	Mode               string                       `json:"mode"`
	Search             string                       `json:"search,omitempty"`
	StatusID           string                       `json:"statusId,omitempty"`
	Descending         bool                         `json:"descending"`
	Columns            *[]string                    `json:"columns,omitempty"`
	AssigneeID         string                       `json:"assigneeId,omitempty"`
	BusinessLineFilter *BusinessLineFilter          `json:"businessLineFilter,omitempty"`
	Filter             *RecordQueryFilter           `json:"filter,omitempty"`
	QuickFilters       []ViewQuickFilter            `json:"quickFilters,omitempty"`
	FormulaSort        *RecordFormulaSort           `json:"formulaSort,omitempty"`
	FieldSorts         []RecordFieldSort            `json:"fieldSorts,omitempty"`
	GroupFieldID       string                       `json:"groupFieldId,omitempty"`
	GroupBy            *ViewGroupBy                 `json:"groupBy,omitempty"`
	Board              *ProjectBoardViewSettings    `json:"board,omitempty"`
	Tree               *ProjectTreeViewSettings     `json:"tree,omitempty"`
	Schedule           *ProjectViewScheduleSettings `json:"schedule,omitempty"`
	Revision           int64                        `json:"revision,omitempty"`
	RecordIDs          *[]string                    `json:"recordIds,omitempty"`
	Access             *ViewAccessSettings          `json:"access,omitempty"`
}

type SavedView struct {
	ViewInput
	ID                 string                        `json:"id"`
	AccessMode         string                        `json:"accessMode,omitempty"`
	CanEdit            bool                          `json:"canEdit"`
	CanQuery           bool                          `json:"canQuery"`
	CanDelete          bool                          `json:"canDelete"`
	CanManageAccess    bool                          `json:"canManageAccess"`
	Stale              bool                          `json:"stale,omitempty"`
	MemberGrantRole    string                        `json:"-"`
	MemberGrantDirect  bool                          `json:"-"`
	ActiveGeneration   int64                         `json:"-"`
	TreeBinding        string                        `json:"-"`
	TreeRevisionState  string                        `json:"-"`
	SettingsRevision   ProjectViewSettingsRevision   `json:"-"`
	MembershipRevision ProjectViewMembershipRevision `json:"-"`
	LifecycleRevision  ProjectViewLifecycleRevision  `json:"-"`
	CanAddFixedMembers bool                          `json:"-"`
}

type ProjectViewEditInput struct {
	ViewInput
	Revision        ProjectViewSettingsRevision `json:"revision"`
	ReplaceCriteria bool                        `json:"replaceCriteria,omitempty"`
}

type ProjectViewSettings struct {
	SavedView
	Revision           ProjectViewSettingsRevision   `json:"revision"`
	MembershipRevision ProjectViewMembershipRevision `json:"membershipRevision,omitempty"`
	CanAddFixedMembers bool                          `json:"canAddFixedMembers,omitempty"`
	LifecycleRevision  ProjectViewLifecycleRevision  `json:"lifecycleRevision,omitempty"`
	CanReplaceCriteria bool                          `json:"canReplaceCriteria"`
}

// Settings returns the settings transport. Other view commands use their own
// revision contract and never accept a settings revision as their row version.
func (view SavedView) Settings() ProjectViewSettings {
	return ProjectViewSettings{
		SavedView:          view,
		Revision:           view.SettingsRevision,
		MembershipRevision: view.MembershipRevision,
		CanAddFixedMembers: view.CanAddFixedMembers,
		LifecycleRevision:  view.LifecycleRevision,
		CanReplaceCriteria: view.CanEdit && (view.Visibility == "private" || view.CanManageAccess),
	}
}

type FixedViewMembershipInput struct {
	Revision        ProjectViewMembershipRevision `json:"revision"`
	AddRecordIDs    []string                      `json:"addRecordIds,omitempty"`
	RemoveRecordIDs []string                      `json:"removeRecordIds,omitempty"`
}

type ViewRecycleBinEntry struct {
	ID                string                       `json:"id"`
	Name              string                       `json:"name"`
	Visibility        string                       `json:"visibility"`
	Revision          ProjectViewLifecycleRevision `json:"revision"`
	DeletedAt         time.Time                    `json:"deletedAt"`
	DeletedByMemberID string                       `json:"deletedByMemberId,omitempty"`
	RowRevision       int64                        `json:"-"`
}

type ViewRecycleBinPage struct {
	Items      []ViewRecycleBinEntry `json:"items"`
	NextCursor string                `json:"nextCursor,omitempty"`
}

type PanoramaViewSource struct {
	Unavailable bool               `json:"unavailable,omitempty"`
	ProjectID   string             `json:"projectId"`
	TypeID      string             `json:"typeId"`
	Filter      *RecordQueryFilter `json:"filter,omitempty"`
}

type PanoramaViewColumnMapping struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	FieldID   string `json:"fieldId"`
}

type PanoramaViewColumn struct {
	Unavailable    bool                        `json:"unavailable,omitempty"`
	ID             string                      `json:"id"`
	Name           string                      `json:"name"`
	Mappings       []PanoramaViewColumnMapping `json:"mappings,omitempty"`
	OperationsKind string                      `json:"operationsKind,omitempty"`
}

// ColumnBindings pins logical columns to authorized project/type/field IDs.
// Only persistence envelopes encode these maps. They are never client inputs.
type ColumnBindings map[string]map[string]map[string]ColumnBinding

type ColumnBinding struct {
	FieldID string `json:"fieldId"`
	Kind    string `json:"kind"`
	// An operand with no matches is still bound to an empty set.
	Options map[string][]string `json:"options,omitempty"`
}

type PanoramaViewOperations struct {
	Bindings      ColumnBindings     `json:"-"`
	Filter        *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID  string             `json:"sortColumnId,omitempty"`
	SortDirection string             `json:"sortDirection,omitempty"`
	GroupColumnID string             `json:"groupColumnId,omitempty"`
}

func (operations PanoramaViewOperations) Active() bool {
	return operations.Filter != nil || operations.SortColumnID != "" || operations.GroupColumnID != ""
}

type PanoramaWorkloadTimelineNodeFilter struct {
	ProjectID string   `json:"projectId"`
	TypeID    string   `json:"typeId"`
	NodeIDs   []string `json:"nodeIds"`
}

type PanoramaWorkloadTimelineDefaults struct {
	Scope                 string                               `json:"scope,omitempty"`
	TeamIDs               []string                             `json:"teamIds,omitempty"`
	MemberIDs             []string                             `json:"memberIds,omitempty"`
	IncludeDirectSubtasks bool                                 `json:"includeDirectSubtasks,omitempty"`
	IncludeUnscheduled    bool                                 `json:"includeUnscheduled,omitempty"`
	IncludeNodeTasks      bool                                 `json:"includeNodeTasks,omitempty"`
	OnlyScheduledMembers  bool                                 `json:"onlyScheduledMembers,omitempty"`
	NodeFilters           []PanoramaWorkloadTimelineNodeFilter `json:"nodeFilters,omitempty"`
	MemberSort            string                               `json:"memberSort,omitempty"`
}

// PanoramaSettingsRevision is the version of a caller's editable settings.
// The SQL row revision stays private to the persistence transaction.
type PanoramaSettingsRevision string

// PanoramaViewAccessRevision binds the editable ACL to its administrator and view.
type PanoramaViewAccessRevision string

// PanoramaRecycleRevision binds a deleted panorama view entry to its caller.
type PanoramaRecycleRevision string

func ValidPanoramaSettingsRevision(revision PanoramaSettingsRevision) bool {
	if len(revision) != sha256.Size*2 {
		return false
	}
	for _, char := range revision {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func ValidPanoramaViewAccessRevision(revision PanoramaViewAccessRevision) bool {
	return ValidPanoramaSettingsRevision(PanoramaSettingsRevision(revision))
}

func ValidPanoramaRecycleRevision(revision PanoramaRecycleRevision) bool {
	return ValidPanoramaSettingsRevision(PanoramaSettingsRevision(revision))
}

type PanoramaViewRecordRef struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type PanoramaViewInput struct {
	Name                     string                            `json:"name"`
	SpaceID                  string                            `json:"spaceId"`
	Visibility               string                            `json:"visibility"`
	Scope                    string                            `json:"scope,omitempty"`
	Sort                     string                            `json:"sort"`
	Sources                  []PanoramaViewSource              `json:"sources,omitempty"`
	Columns                  []PanoramaViewColumn              `json:"columns,omitempty"`
	DefaultOperations        *PanoramaViewOperations           `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults *PanoramaWorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
	Access                   *ViewAccessSettings               `json:"access,omitempty"`
	Records                  *[]PanoramaViewRecordRef          `json:"records,omitempty"`
}

type PanoramaView struct {
	PanoramaViewInput
	Revision                    PanoramaSettingsRevision `json:"revision"`
	ID                          string                   `json:"id"`
	AccessMode                  string                   `json:"accessMode,omitempty"`
	CanEdit                     bool                     `json:"canEdit"`
	CanDelete                   bool                     `json:"canDelete"`
	CanManageAccess             bool                     `json:"canManageAccess"`
	HasWorkloadTimelineDefaults bool                     `json:"hasWorkloadTimelineDefaults,omitempty"`
	WorkloadNavigationPublished bool                     `json:"workloadNavigationPublished,omitempty"`
	ColumnKinds                 map[string]string        `json:"-"`
	MemberGrantDirect           bool                     `json:"-"`
	RowRevision                 int64                    `json:"-"`
	ActiveGeneration            int64                    `json:"-"`
	MembershipFingerprint       string                   `json:"-"`
	VisibleMembershipCount      int                      `json:"-"`
}

// PanoramaViewEditInput updates the caller's visible portion of saved settings.
// Omitted sections keep their existing value. An empty list clears the visible
// entries in its section, and an empty defaults object explicitly clears it.
type PanoramaViewEditInput struct {
	RebindFields             bool                              `json:"rebindFields,omitempty"`
	Revision                 PanoramaSettingsRevision          `json:"revision"`
	Name                     *string                           `json:"name,omitempty"`
	Sort                     *string                           `json:"sort,omitempty"`
	Sources                  *[]PanoramaViewSource             `json:"sources,omitempty"`
	Columns                  *[]PanoramaViewColumn             `json:"columns,omitempty"`
	DefaultOperations        *PanoramaViewOperations           `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults *PanoramaWorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
}

type PanoramaViewAccessInput struct {
	ViewAccessSettings
	Revision PanoramaViewAccessRevision `json:"revision"`
}

type PanoramaViewMembershipInput struct {
	Revision      PanoramaSettingsRevision `json:"revision"`
	AddRecords    []PanoramaViewRecordRef  `json:"addRecords,omitempty"`
	RemoveRecords []PanoramaViewRecordRef  `json:"removeRecords,omitempty"`
}

type PanoramaViewRecycleBinEntry struct {
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	Visibility        string                  `json:"visibility"`
	Revision          PanoramaRecycleRevision `json:"revision"`
	DeletedAt         time.Time               `json:"deletedAt"`
	DeletedByMemberID string                  `json:"deletedByMemberId,omitempty"`
}

type PanoramaViewRecycleBinPage struct {
	Items      []PanoramaViewRecycleBinEntry `json:"items"`
	NextCursor string                        `json:"nextCursor,omitempty"`
}

type PanoramaWorkloadViewPin struct {
	ViewID   string    `json:"viewId"`
	SpaceID  string    `json:"spaceId"`
	Name     string    `json:"name"`
	PinnedAt time.Time `json:"pinnedAt"`
}

type PanoramaWorkloadNavigationPublication struct {
	Revision  PanoramaSettingsRevision `json:"revision"`
	Published bool                     `json:"published"`
}

type PanoramaMetricDateRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

type PanoramaMetricFormula struct {
	Operator string                       `json:"operator"`
	Left     PanoramaMetricFormulaOperand `json:"left"`
	Right    PanoramaMetricFormulaOperand `json:"right"`
}

type PanoramaMetricFormulaOperand struct {
	MeasureID string  `json:"measureId,omitempty"`
	Value     *string `json:"value,omitempty"`
}

type PanoramaMetricDimension struct {
	Kind        string `json:"kind"`
	ColumnID    string `json:"columnId,omitempty"`
	Property    string `json:"property,omitempty"`
	Granularity string `json:"granularity,omitempty"`
}

// ValidMetricDateGranularity reports whether a supplied date period is supported.
func ValidMetricDateGranularity(granularity string) bool {
	switch granularity {
	case "day", "week", "month", "quarter":
		return true
	}
	return false
}

// MetricDateProperty identifies the work item properties that accept a date granularity.
func MetricDateProperty(property string) bool {
	switch property {
	case "created_at", "updated_at", "start_date", "due_date":
		return true
	}
	return false
}

// ValidMetricProperty checks the property and its applicability to a date period.
func ValidMetricProperty(property, granularity string) bool {
	switch property {
	case "status", "statusCategory", "type", "assignee":
		return granularity == ""
	}
	return MetricDateProperty(property) && (granularity == "" || ValidMetricDateGranularity(granularity))
}

// MetricDimensionOnly reports column kinds usable for grouping but not scalar filters.
func MetricDimensionOnly(kind string) bool {
	switch kind {
	case "member", "multi_member", "multi_select", "tags":
		return true
	}
	return false
}

// MetricColumnKind reports whether a work item field can supply bucket keys.
func MetricColumnKind(kind string) bool {
	switch kind {
	case "text", "number", "percentage", "date", "boolean", "select":
		return true
	}
	return MetricDimensionOnly(kind)
}

type PanoramaMetricMeasure struct {
	ID        string                 `json:"id"`
	Operation string                 `json:"operation"`
	ColumnID  string                 `json:"columnId,omitempty"`
	Filter    *RecordQueryFilter     `json:"filter,omitempty"`
	Formula   *PanoramaMetricFormula `json:"formula,omitempty"`
}

type PanoramaMetricQueryInput struct {
	Bindings              ColumnBindings            `json:"-"`
	Object                string                    `json:"object,omitempty"`
	DateRange             *PanoramaMetricDateRange  `json:"dateRange,omitempty"`
	ActualDateRange       *PanoramaMetricDateRange  `json:"actualDateRange,omitempty"`
	IncludeDirectSubtasks bool                      `json:"includeDirectSubtasks,omitempty"`
	TeamIDs               []string                  `json:"teamIds,omitempty"`
	Search                string                    `json:"search,omitempty"`
	Filter                *RecordQueryFilter        `json:"filter,omitempty"`
	Dimensions            []PanoramaMetricDimension `json:"dimensions,omitempty"`
	Measures              []PanoramaMetricMeasure   `json:"measures"`
}

type PanoramaMetricBucket struct {
	Keys     []*string          `json:"keys"`
	RowCount int64              `json:"rowCount"`
	Values   map[string]*string `json:"values"`
}

type MetricChartDisplay struct {
	Type       string            `json:"type"`
	Dimensions []int             `json:"dimensions,omitempty"`
	MeasureIDs []string          `json:"measureIds,omitempty"`
	Sort       *MetricChartSort  `json:"sort,omitempty"`
	TopN       int               `json:"topN,omitempty"`
	ShowValues bool              `json:"showValues,omitempty"`
	Pivot      *MetricChartPivot `json:"pivot,omitempty"`
}

type MetricChartSort struct {
	Dimension *int   `json:"dimension,omitempty"`
	MeasureID string `json:"measureId,omitempty"`
	Direction string `json:"direction"`
}

type MetricChartPivot struct {
	RowDimensions    []int `json:"rowDimensions"`
	ColumnDimensions []int `json:"columnDimensions"`
}

type MetricChartPivotResult struct {
	Rows    [][]*string            `json:"rows"`
	Columns [][]*string            `json:"columns"`
	Cells   []MetricChartPivotCell `json:"cells"`
}

type MetricChartPivotCell struct {
	Row      int                `json:"row"`
	Column   int                `json:"column"`
	RowCount int64              `json:"rowCount"`
	Values   map[string]*string `json:"values"`
}

type (
	MetricChartRef             = notificationmodel.MetricChartRef
	MetricChartSnapshotSummary = notificationmodel.MetricChartSnapshotSummary
)

type MetricChartOwner struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

type MetricChartInput struct {
	RebindFields bool                     `json:"rebindFields,omitempty"`
	Name         string                   `json:"name"`
	Query        PanoramaMetricQueryInput `json:"query"`
	Display      MetricChartDisplay       `json:"display"`
	Revision     int64                    `json:"revision,omitempty"`
	UpdateMode   string                   `json:"updateMode,omitempty"`
}

type MetricBoardChartSettings struct {
	Source MetricBoardChartSource `json:"source"`
	Layout json.RawMessage        `json:"layout,omitempty"`
}

// PanoramaMetricSourcePublication freezes the panorama source configuration for
// published and snapshot-mode metric charts.
type PanoramaMetricSourcePublication struct {
	DefaultBindings   ColumnBindings          `json:"defaultBindings,omitempty"`
	Sort              string                  `json:"sort"`
	Scope             string                  `json:"scope,omitempty"`
	Sources           []PanoramaViewSource    `json:"sources"`
	Columns           []PanoramaViewColumn    `json:"columns,omitempty"`
	ColumnKinds       map[string]string       `json:"columnKinds,omitempty"`
	DefaultOperations *PanoramaViewOperations `json:"defaultOperations,omitempty"`
}

type MetricChart struct {
	ID                  string                           `json:"id"`
	Name                string                           `json:"name"`
	Owner               MetricChartOwner                 `json:"owner"`
	Revision            int64                            `json:"revision"`
	Query               *PanoramaMetricQueryInput        `json:"query,omitempty"`
	Display             *MetricChartDisplay              `json:"display,omitempty"`
	Available           bool                             `json:"available"`
	UpdateMode          string                           `json:"updateMode"`
	BoardSettings       *MetricBoardChartSettings        `json:"-"`
	PanoramaPublication *PanoramaMetricSourcePublication `json:"-"`
}

type MetricChartRecycleBinEntry struct {
	ID                string           `json:"id"`
	Name              string           `json:"name"`
	Owner             MetricChartOwner `json:"owner"`
	Revision          int64            `json:"revision"`
	DeletedAt         time.Time        `json:"deletedAt"`
	DeletedByMemberID string           `json:"deletedByMemberId,omitempty"`
}

type MetricChartRecycleBinPage struct {
	Items      []MetricChartRecycleBinEntry `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

type MetricBoardScope struct {
	SpaceID   string `json:"spaceId,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
}

type MetricBoardTypeFilter struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
}

type MetricBoardFilters struct {
	CreatedFrom       *time.Time              `json:"createdFrom,omitempty"`
	CreatedBefore     *time.Time              `json:"createdBefore,omitempty"`
	AssigneeMemberIDs []string                `json:"assigneeMemberIds,omitempty"`
	WorkItemTypes     []MetricBoardTypeFilter `json:"workItemTypes,omitempty"`
}

type MetricBoard struct {
	MetricBoardScope
	ID                string             `json:"id"`
	Name              string             `json:"name"`
	Filters           MetricBoardFilters `json:"filters,omitzero"`
	Revision          int64              `json:"revision"`
	AccessMode        string             `json:"accessMode"`
	CanEdit           bool               `json:"canEdit"`
	CanDelete         bool               `json:"canDelete"`
	CanManageAccess   bool               `json:"canManageAccess"`
	MemberGrantDirect bool               `json:"-"`
}

type MetricBoardInput struct {
	Name     string              `json:"name"`
	Filters  MetricBoardFilters  `json:"filters"`
	Access   *ViewAccessSettings `json:"access,omitempty"`
	Revision int64               `json:"revision,omitempty"`
}

type MetricBoardRecycleBinEntry struct {
	MetricBoardScope
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type MetricBoardRecycleBinPage struct {
	Items      []MetricBoardRecycleBinEntry `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

type MetricBoardChartSource struct {
	Kind      string               `json:"kind"`
	ProjectID string               `json:"projectId,omitempty"`
	ViewID    string               `json:"viewId,omitempty"`
	Sources   []PanoramaViewSource `json:"sources,omitempty"`
	Columns   []PanoramaViewColumn `json:"columns,omitempty"`
}

type MetricBoardChartInput struct {
	MetricChartInput
	Source MetricBoardChartSource `json:"source"`
	Layout json.RawMessage        `json:"layout,omitempty"`
}

type MetricBoardChart struct {
	MetricChart
	Source *MetricBoardChartSource `json:"source,omitempty"`
	Layout json.RawMessage         `json:"layout,omitempty"`
}

type MetricChartSnapshotRefreshInput struct {
	Chart         MetricChartRef `json:"chart"`
	ChartRevision int64          `json:"chartRevision"`
}

type MetricChartSnapshotResult struct {
	Buckets []PanoramaMetricBucket  `json:"buckets"`
	Pivot   *MetricChartPivotResult `json:"pivot,omitempty"`
	Display MetricChartDisplay      `json:"display"`
}

type MetricChartSnapshot struct {
	MetricChartSnapshotSummary
	Chart     MetricChartRef             `json:"chart"`
	Available bool                       `json:"available"`
	Result    *MetricChartSnapshotResult `json:"result,omitempty"`
}

type RecordRelatedViewOperations struct {
	Bindings      RelatedViewBindings `json:"-"`
	Filter        *RecordQueryFilter  `json:"filter,omitempty"`
	SortColumnID  string              `json:"sortColumnId,omitempty"`
	SortDirection string              `json:"sortDirection,omitempty"`
	GroupColumnID string              `json:"groupColumnId,omitempty"`
}

func (operations RecordRelatedViewOperations) Active() bool {
	return operations.Filter != nil || operations.SortColumnID != "" || operations.GroupColumnID != ""
}

type RecordRelatedViewSettings struct {
	ViewID         string                       `json:"viewId"`
	FormID         string                       `json:"formId"`
	ConfigRevision int64                        `json:"configRevision"`
	Revision       int64                        `json:"revision"`
	CanEdit        bool                         `json:"canEdit"`
	HasOverride    bool                         `json:"hasOverride"`
	Operations     *RecordRelatedViewOperations `json:"operations,omitempty"`
}

type RecordRelatedViewSettingsInput struct {
	ExpectedConfigRevision int64                        `json:"expectedConfigRevision"`
	ExpectedFormID         string                       `json:"expectedFormId"`
	ExpectedRevision       int64                        `json:"expectedRevision"`
	Operations             *RecordRelatedViewOperations `json:"operations,omitempty"`
	ResetToDefaults        bool                         `json:"resetToDefaults,omitempty"`
}

// ValidMetricChartID reports whether id is a canonical UUIDv7 chart identifier.
func ValidMetricChartID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidMetricBoardID reports whether id is a canonical UUIDv7 board identifier.
func ValidMetricBoardID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidMetricChartSnapshotID reports whether id is a canonical UUIDv7 snapshot identifier.
func ValidMetricChartSnapshotID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

// ValidWorkItemID reports whether id is a canonical UUIDv7 work item identifier.
func ValidWorkItemID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}
