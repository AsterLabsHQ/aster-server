// Package panorama provides read-only queries for panorama views,
// panorama/space workload timelines, workload navigation, and workload source options.
package panorama

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"ones.local/backend/internal/domain/planning"
)

const (
	// MaxSources is the maximum number of sources supported in a panorama view or node filter list.
	MaxSources = 200

	viewScopeFixed                 = "fixed"
	participantsRecordVisibility   = "participants"
	recordQueryCreatedDesc         = "created_desc"
	recordQueryCreatedAsc          = "created_asc"
	recordQueryTitleAsc            = "title_asc"
	recordQueryTitleDesc           = "title_desc"
	maxPanoramaMetricObjectParents = 500
	maxPanoramaMetricObjects       = 5000
	maxPanoramaMetricTeams         = 20
	maxPanoramaMetricScalarBytes   = 4096
	panoramaMetricRecurringDigits  = 12
	maxSpaceWorkloadSources        = 200

	nodeInactive  = "inactive"
	nodeWaiting   = "waiting"
	nodeActive    = "active"
	nodeCompleted = "completed"
	nodeSkipped   = "skipped"

	automaticNodeCompletion      = "automatic"
	nodeAssigneeModeRoleLinked   = "role_linked"
	nodeAssigneeModeRoleScope    = "role_scope"
	nodeAssigneeModeDirect       = "direct"
	nodeScheduleModeNodeTotal    = "node_total"
	nodeScheduleModePerPerson    = "per_person"
	nodeScheduleModeDynamic      = "dynamic"
	recordNodeAttemptPage        = 20
	maxBusinessLineDepth         = 32
	businessLineNodeSuperAdmin   = "super_admin"
	defaultTenantStandardMinutes = 480
)

// ReadRevision identifies the effective authorized settings for a panorama read.
type ReadRevision string

// WorkItemRevision identifies the caller-scoped work item revision.
type WorkItemRevision string

// Valid reports whether revision is a well-formed 64-character lowercase SHA-256 hex digest.
func (revision WorkItemRevision) Valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

// RecordQueryFilter represents a boolean tree of work item or mapped-column filter predicates.
type RecordQueryFilter struct {
	All           []RecordQueryFilter `json:"all,omitempty"`
	Any           []RecordQueryFilter `json:"any,omitempty"`
	FieldID       string              `json:"fieldId,omitempty"`
	Operator      string              `json:"operator,omitempty"`
	Value         json.RawMessage     `json:"value,omitempty"`
	AnchorFieldID string              `json:"anchorFieldId,omitempty"`
}

// ViewOperations specifies mapped-column filtering, sorting, and grouping for a panorama view.
type ViewOperations struct {
	Filter        *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID  string             `json:"sortColumnId,omitempty"`
	SortDirection string             `json:"sortDirection,omitempty"`
	GroupColumnID string             `json:"groupColumnId,omitempty"`
}

func (operations ViewOperations) active() bool {
	return operations.Filter != nil || operations.SortColumnID != "" || operations.GroupColumnID != ""
}

// ViewQueryInput specifies parameters for QueryPanoramaView.
type ViewQueryInput struct {
	Search           string             `json:"search,omitempty"`
	Limit            int                `json:"limit,omitempty"`
	Cursor           string             `json:"cursor,omitempty"`
	Filter           *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID     string             `json:"sortColumnId,omitempty"`
	SortDirection    string             `json:"sortDirection,omitempty"`
	GroupColumnID    string             `json:"groupColumnId,omitempty"`
	SkipViewDefaults bool               `json:"skipViewDefaults,omitempty"`
}

// Project describes the source project metadata projected onto panorama query rows.
type Project struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	SpaceID           string `json:"spaceId"`
	TemplateID        string `json:"templateId,omitempty"`
	TemplateRevision  int64  `json:"templateRevision,omitempty"`
	LifecycleRevision int64  `json:"lifecycleRevision,omitempty"`
}

// RecordHierarchyParent identifies a work item's hierarchy parent.
type RecordHierarchyParent struct {
	ID          string `json:"id"`
	DisplayCode string `json:"displayCode,omitempty"`
	TypeID      string `json:"typeId"`
	Title       string `json:"title"`
}

// RecordQueryItem holds projected work item fields for a query row.
type RecordQueryItem struct {
	ID                    string                     `json:"id"`
	Parent                *RecordHierarchyParent     `json:"parent,omitempty"`
	ChildCount            *int64                     `json:"childCount,omitempty"`
	DisplayCode           string                     `json:"displayCode,omitempty"`
	TypeID                string                     `json:"typeId"`
	BusinessLineID        string                     `json:"businessLineId,omitempty"`
	Title                 string                     `json:"title"`
	Status                string                     `json:"status"`
	WorkItemRevision      WorkItemRevision           `json:"-"`
	Revision              int64                      `json:"revision"`
	Values                map[string]json.RawMessage `json:"values"`
	AssigneeIDs           []string                   `json:"assigneeIds"`
	CreatedAt             time.Time                  `json:"createdAt"`
	CanEdit               bool                       `json:"canEdit"`
	HasNewWorkflowVersion *bool                      `json:"hasNewWorkflowVersion,omitempty"`
}

// WorkItemQuerySnapshot pairs a projected work item row with its scoped revision.
type WorkItemQuerySnapshot struct {
	RecordQueryItem
	Revision WorkItemRevision `json:"revision"`
}

// ViewItem is one row in a QueryPanoramaView response page.
type ViewItem struct {
	Project        *Project              `json:"project,omitempty"`
	ProjectID      string                `json:"projectId,omitempty"`
	SpaceName      string                `json:"spaceName"`
	TypeName       string                `json:"typeName"`
	StatusName     string                `json:"statusName,omitempty"`
	StatusCategory string                `json:"statusCategory,omitempty"`
	GroupValue     *string               `json:"groupValue,omitempty"`
	Record         WorkItemQuerySnapshot `json:"record"`
	DisplayValues  map[string]string     `json:"displayValues,omitempty"`
}

// ViewPage is the paginated result returned by QueryPanoramaView.
type ViewPage struct {
	Items        []ViewItem   `json:"items"`
	ViewRevision ReadRevision `json:"viewRevision"`
	NextCursor   string       `json:"nextCursor,omitempty"`
}

// MetricDateRange specifies an inclusive YYYY-MM-DD date window.
type MetricDateRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

// WorkCalendarDay describes whether one calendar day is a working day.
type WorkCalendarDay struct {
	Date        string `json:"date"`
	Working     bool   `json:"working"`
	Source      string `json:"source"`
	HolidayName string `json:"holidayName,omitempty"`
}

// WorkloadTimelineNodeFilter restricts workload projection for a source to selected workflow nodes.
type WorkloadTimelineNodeFilter struct {
	ProjectID string   `json:"projectId"`
	TypeID    string   `json:"typeId"`
	NodeIDs   []string `json:"nodeIds"`
}

// WorkloadTimelineDefaults stores saved workload timeline query preferences on a panorama view.
type WorkloadTimelineDefaults struct {
	Scope                 string                       `json:"scope,omitempty"`
	TeamIDs               []string                     `json:"teamIds,omitempty"`
	MemberIDs             []string                     `json:"memberIds,omitempty"`
	IncludeDirectSubtasks bool                         `json:"includeDirectSubtasks,omitempty"`
	IncludeUnscheduled    bool                         `json:"includeUnscheduled,omitempty"`
	IncludeNodeTasks      bool                         `json:"includeNodeTasks,omitempty"`
	OnlyScheduledMembers  bool                         `json:"onlyScheduledMembers,omitempty"`
	NodeFilters           []WorkloadTimelineNodeFilter `json:"nodeFilters,omitempty"`
	MemberSort            string                       `json:"memberSort,omitempty"`
}

// WorkloadTimelineInput specifies parameters for QueryPanoramaWorkloadTimeline and QuerySpaceWorkloadTimeline.
type WorkloadTimelineInput struct {
	Scope                 string                       `json:"scope,omitempty"`
	DateRange             MetricDateRange              `json:"dateRange"`
	TeamIDs               []string                     `json:"teamIds,omitempty"`
	MemberIDs             []string                     `json:"memberIds,omitempty"`
	Search                string                       `json:"search,omitempty"`
	IncludeDirectSubtasks bool                         `json:"includeDirectSubtasks,omitempty"`
	IncludeUnscheduled    bool                         `json:"includeUnscheduled,omitempty"`
	IncludeNodeTasks      bool                         `json:"includeNodeTasks,omitempty"`
	OnlyScheduledMembers  bool                         `json:"onlyScheduledMembers,omitempty"`
	NodeFilters           []WorkloadTimelineNodeFilter `json:"nodeFilters,omitempty"`
	MemberSort            string                       `json:"memberSort,omitempty"`
	UseViewDefaults       bool                         `json:"useViewDefaults,omitempty"`
	Limit                 int                          `json:"limit,omitempty"`
	Cursor                string                       `json:"cursor,omitempty"`
}

// PanoramaWorkloadTimelinePage wraps WorkloadTimelinePage with the view's authorized read revision.
type PanoramaWorkloadTimelinePage struct {
	WorkloadTimelinePage
	ViewRevision ReadRevision `json:"viewRevision"`
}

// WorkloadTimelinePage is the paginated result of a workload timeline query.
type WorkloadTimelinePage struct {
	CalendarRevision int64                    `json:"calendarRevision"`
	DateRange        MetricDateRange          `json:"dateRange"`
	Days             []WorkCalendarDay        `json:"days"`
	Members          []WorkloadTimelineMember `json:"members"`
	Items            []WorkloadTimelineItem   `json:"items"`
	NextCursor       string                   `json:"nextCursor,omitempty"`
}

// WorkloadTimelineMember summarizes one member's workload timeline items.
type WorkloadTimelineMember struct {
	MemberID               string  `json:"memberId"`
	Name                   string  `json:"name"`
	ScheduledCount         int     `json:"scheduledCount"`
	ScheduledWorkItemCount int     `json:"scheduledWorkItemCount"`
	IncompleteCount        int     `json:"incompleteCount"`
	UnscheduledCount       int     `json:"unscheduledCount"`
	AllocatedMinutes       *string `json:"allocatedMinutes,omitempty"`
}

// WorkloadTimelineItem represents one projected member workload row on the timeline.
type WorkloadTimelineItem struct {
	MemberID         string                     `json:"memberId"`
	ProjectID        string                     `json:"projectId"`
	ProjectName      string                     `json:"projectName"`
	RecordID         string                     `json:"recordId"`
	ParentRecordID   string                     `json:"parentRecordId"`
	RecordTitle      string                     `json:"recordTitle"`
	RecordTypeID     string                     `json:"recordTypeId"`
	Kind             string                     `json:"kind"`
	NodeID           string                     `json:"nodeId,omitempty"`
	Name             string                     `json:"name"`
	Status           string                     `json:"status"`
	PlannedStartDate string                     `json:"plannedStartDate,omitempty"`
	PlannedDueDate   string                     `json:"plannedDueDate,omitempty"`
	EstimatedMinutes *int                       `json:"estimatedMinutes,omitempty"`
	AllocatedMinutes *string                    `json:"allocatedMinutes,omitempty"`
	ScheduleStatus   string                     `json:"scheduleStatus"`
	Segments         []WorkloadTimelineSegment  `json:"segments"`
	NodeTasks        []WorkloadTimelineNodeTask `json:"nodeTasks,omitempty"`
}

// WorkloadTimelineNodeTask describes one task bound to a projected workflow node on the timeline.
type WorkloadTimelineNodeTask struct {
	RecordID               string           `json:"recordId"`
	RecordTypeID           string           `json:"recordTypeId"`
	Title                  string           `json:"title"`
	Status                 string           `json:"status"`
	Revision               WorkItemRevision `json:"revision"`
	ScheduleStatus         string           `json:"scheduleStatus"`
	PlannedStartDate       string           `json:"plannedStartDate,omitempty"`
	PlannedDueDate         string           `json:"plannedDueDate,omitempty"`
	DisplayStartDate       string           `json:"displayStartDate,omitempty"`
	DisplayDueDate         string           `json:"displayDueDate,omitempty"`
	TaskEstimatedMinutes   *int             `json:"taskEstimatedMinutes,omitempty"`
	MemberEstimatedMinutes *int             `json:"memberEstimatedMinutes,omitempty"`
	AllocatedMinutes       *string          `json:"allocatedMinutes,omitempty"`
}

// WorkloadTimelineSegment is one schedule interval on a workload timeline item.
type WorkloadTimelineSegment struct {
	StartDate        string `json:"startDate,omitempty"`
	DueDate          string `json:"dueDate,omitempty"`
	DisplayStartDate string `json:"displayStartDate,omitempty"`
	DisplayDueDate   string `json:"displayDueDate,omitempty"`
	EstimatedMinutes *int   `json:"estimatedMinutes,omitempty"`
}

// WorkloadNavigationView identifies a space-published system workload view.
type WorkloadNavigationView struct {
	ViewID  string `json:"viewId"`
	SpaceID string `json:"spaceId"`
	Name    string `json:"name"`
}

// WorkloadViewPin identifies a personally pinned workload view.
type WorkloadViewPin struct {
	ViewID   string    `json:"viewId"`
	SpaceID  string    `json:"spaceId"`
	Name     string    `json:"name"`
	PinnedAt time.Time `json:"pinnedAt"`
}

// WorkloadNavigation returns the system-published and personally pinned workload views in a space.
type WorkloadNavigation struct {
	System   []WorkloadNavigationView `json:"system"`
	Personal []WorkloadViewPin        `json:"personal"`
}

// WorkloadSourceOptions describes a project's workload-capable work item types and nodes.
type WorkloadSourceOptions struct {
	ProjectID      string                 `json:"projectId"`
	ProjectName    string                 `json:"projectName"`
	ConfigRevision int64                  `json:"configRevision"`
	Types          []WorkloadSourceOption `json:"types"`
}

// WorkloadSourceOption describes one readable work item type's workload capabilities.
type WorkloadSourceOption struct {
	TypeID                 string               `json:"typeId"`
	Name                   string               `json:"name"`
	ScheduleKinds          []string             `json:"scheduleKinds"`
	TeamWorkloadConfigured bool                 `json:"teamWorkloadConfigured"`
	Nodes                  []WorkloadSourceNode `json:"nodes"`
}

// WorkloadSourceNode describes one schedulable manual workflow node on a work item type.
type WorkloadSourceNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Shared view, column, and option representations.

// ViewSource identifies one (project, work item type) source and optional filter.
type ViewSource struct {
	ProjectID string             `json:"projectId"`
	TypeID    string             `json:"typeId"`
	Filter    *RecordQueryFilter `json:"filter,omitempty"`
}

type viewSource = ViewSource

// ViewColumnMapping maps a panorama or cross-project column to a project type field.
type ViewColumnMapping struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	FieldID   string `json:"fieldId"`
}

type viewColumnMapping = ViewColumnMapping

// ViewColumn defines one mapped column on a panorama or cross-project source.
type ViewColumn struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Mappings       []ViewColumnMapping `json:"mappings,omitempty"`
	OperationsKind string              `json:"operationsKind,omitempty"`
}

type viewColumn = ViewColumn

// ViewRecordRef identifies a (project, record) pair in a fixed panorama view.
type ViewRecordRef struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type viewRecordRef = ViewRecordRef

type storedPanoramaViewSettings struct {
	Name                        string                    `json:"name"`
	SpaceID                     string                    `json:"spaceId"`
	Visibility                  string                    `json:"visibility"`
	Scope                       string                    `json:"scope,omitempty"`
	Sort                        string                    `json:"sort"`
	Sources                     []viewSource              `json:"sources,omitempty"`
	Columns                     []viewColumn              `json:"columns,omitempty"`
	DefaultOperations           *ViewOperations           `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults    *WorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
	ColumnKinds                 map[string]string         `json:"columnKinds,omitempty"`
	WorkloadNavigationPublished bool                      `json:"workloadNavigationPublished,omitempty"`
}

type storedPanoramaView struct {
	ID                          string
	SpaceID                     string
	Visibility                  string
	Scope                       string
	Name                        string
	Sort                        string
	Sources                     []viewSource
	Columns                     []viewColumn
	DefaultOperations           *ViewOperations
	WorkloadTimelineDefaults    *WorkloadTimelineDefaults
	ColumnKinds                 map[string]string
	WorkloadNavigationPublished bool
}

// OptionDef describes one select/multi-select option on a work item field.
type OptionDef struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type optionDef = OptionDef

type fieldDef struct {
	ID           string             `json:"id"`
	Kind         string             `json:"kind"`
	Options      []optionDef        `json:"options,omitempty"`
	ReadRoleIDs  []string           `json:"readRoleIds,omitempty"`
	ReadGroupIDs []string           `json:"readGroupIds,omitempty"`
	Formula      *formulaDefinition `json:"formula,omitempty"`
}

func (field fieldDef) hasReadRestrictions() bool {
	return len(field.ReadRoleIDs) > 0 || len(field.ReadGroupIDs) > 0
}

type overallScheduleDef struct {
	DateRangeFieldID string   `json:"dateRangeFieldId"`
	EstimateFieldID  string   `json:"estimateFieldId"`
	RoleIDs          []string `json:"roleIds"`
}

type actionRule struct {
	ProjectEditors bool     `json:"projectEditors,omitempty"`
	Creator        bool     `json:"creator,omitempty"`
	Assignees      bool     `json:"assignees,omitempty"`
	RoleIDs        []string `json:"roleIds,omitempty"`
	GroupIDs       []string `json:"groupIds,omitempty"`
	Applications   bool     `json:"applications,omitempty"`
}

type actionPolicy struct {
	TeamWorkload *actionRule `json:"teamWorkload,omitempty"`
}

type entityTypeDef struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	IsTask          bool                `json:"isTask"`
	Disabled        bool                `json:"disabled,omitempty"`
	Visibility      string              `json:"visibility,omitempty"`
	ReadGroupIDs    []string            `json:"readGroupIds,omitempty"`
	VisibilityRules []json.RawMessage   `json:"visibilityRules,omitempty"`
	ActionPolicy    *actionPolicy       `json:"actionPolicy,omitempty"`
	OverallSchedule *overallScheduleDef `json:"overallSchedule,omitempty"`
	Fields          []fieldDef          `json:"fields"`
}

func entityTypeUnrestricted(kind entityTypeDef) bool {
	return (kind.Visibility == "" || kind.Visibility == "project") && len(kind.ReadGroupIDs) == 0 && len(kind.VisibilityRules) == 0
}

type workflowNode struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Completion       string   `json:"completion"`
	Restricted       bool     `json:"restricted,omitempty"`
	AssigneeMode     string   `json:"assigneeMode,omitempty"`
	RoleIDs          []string `json:"roleIds,omitempty"`
	ScheduleMode     string   `json:"defaultScheduleMode,omitempty"`
	TrackUnscheduled bool     `json:"trackUnscheduled,omitempty"`
	Milestone        bool     `json:"milestone,omitempty"`
}

func effectiveNodeAssigneeMode(node workflowNode) string {
	if node.AssigneeMode == "" {
		return nodeAssigneeModeRoleLinked
	}
	return node.AssigneeMode
}

func effectiveNodeScheduleMode(node workflowNode) string {
	if node.ScheduleMode == "" {
		return nodeScheduleModeNodeTotal
	}
	return node.ScheduleMode
}

func recordNodeSupportsPersonalPlan(node workflowNode) bool {
	return node.Completion != automaticNodeCompletion && !node.Milestone
}

type workflowNodeEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type nodeFlowDef struct {
	StartNodeID       string             `json:"startNodeId"`
	CompletedStatusID string             `json:"completedStatusId"`
	Nodes             []workflowNode     `json:"nodes"`
	Edges             []workflowNodeEdge `json:"edges"`
}

type projectWorkflowDef struct {
	ID       string       `json:"id"`
	NodeFlow *nodeFlowDef `json:"nodeFlow,omitempty"`
}

type projectWorkItemTypeDef struct {
	ID                string   `json:"id"`
	DefaultWorkflowID string   `json:"defaultWorkflowId"`
	WorkflowIDs       []string `json:"workflowIds"`
}

type projectRollup struct {
	ID           string             `json:"id"`
	SourceTypeID string             `json:"sourceTypeId"`
	Path         []projectRollupHop `json:"path"`
	Operation    string             `json:"operation"`
	FieldID      string             `json:"fieldId,omitempty"`
}

type projectRollupHop struct {
	Kind        string   `json:"kind,omitempty"`
	RelationID  string   `json:"relationId,omitempty"`
	RelationIDs []string `json:"relationIds,omitempty"`
	Direction   string   `json:"direction,omitempty"`
	TypeID      string   `json:"typeId,omitempty"`
}

type projectDefinition struct {
	Revision  int64                    `json:"revision"`
	Types     []projectWorkItemTypeDef `json:"types"`
	Workflows []projectWorkflowDef     `json:"workflows"`
	Rollups   []projectRollup          `json:"rollups,omitempty"`
}

type itemSchedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

func (schedule *itemSchedule) columns() (string, string, *int) {
	if schedule == nil {
		return "", "", nil
	}
	return schedule.StartDate, schedule.DueDate, schedule.EstimateMinutes
}

type workCalendarRule struct {
	Date            string `json:"date"`
	Working         bool   `json:"working"`
	RepeatEveryDays int    `json:"repeatEveryDays,omitempty"`
	UntilDate       string `json:"untilDate,omitempty"`
}

type tenantWorkCalendar struct {
	Revision             int64                           `json:"revision"`
	WorkingWeekdays      []int                           `json:"workingWeekdays"`
	HolidayRegion        string                          `json:"holidayRegion,omitempty"`
	Rules                []workCalendarRule              `json:"rules"`
	StandardDailyMinutes int                             `json:"standardDailyMinutes"`
	holidays             *planning.RegionalHolidayLookup `json:"-"`
}
