package panorama

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

const (
	// MaxSources is the maximum number of sources supported in a panorama view or node filter list.
	MaxSources = 200

	ViewScopeFixed                 = "fixed"
	ParticipantsRecordVisibility   = "participants"
	RecordQueryCreatedDesc         = "created_desc"
	RecordQueryCreatedAsc          = "created_asc"
	RecordQueryTitleAsc            = "title_asc"
	RecordQueryTitleDesc           = "title_desc"
	MaxPanoramaMetricObjectParents = 500
	MaxPanoramaMetricObjects       = 5000
	MaxPanoramaMetricTeams         = 20
	maxPanoramaMetricScalarBytes   = 4096
	panoramaMetricRecurringDigits  = 12
	MaxSpaceWorkloadSources        = 200

	NodeInactive  = "inactive"
	NodeWaiting   = "waiting"
	NodeActive    = "active"
	nodeCompleted = "completed"
	nodeSkipped   = "skipped"

	AutomaticNodeCompletion      = "automatic"
	NodeAssigneeModeRoleLinked   = "role_linked"
	NodeAssigneeModeRoleScope    = "role_scope"
	nodeAssigneeModeDirect       = "direct"
	NodeScheduleModeNodeTotal    = "node_total"
	NodeScheduleModePerPerson    = "per_person"
	NodeScheduleModeDynamic      = "dynamic"
	RecordNodeAttemptPage        = 20
	MaxBusinessLineDepth         = 32
	BusinessLineNodeSuperAdmin   = "super_admin"
	DefaultTenantStandardMinutes = 480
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
type RecordQueryFilter = viewsmodel.RecordQueryFilter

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

// RecordTermination records when, by whom, and why a work item was terminated.
type RecordTermination struct {
	At       time.Time `json:"at"`
	MemberID string    `json:"memberId"`
	ReasonID string    `json:"reasonId,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// RecordFreeze records when, by whom, and why a work item was frozen.
type RecordFreeze struct {
	At       time.Time `json:"at"`
	MemberID string    `json:"memberId"`
	Note     string    `json:"note,omitempty"`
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
	Termination           *RecordTermination         `json:"termination,omitempty"`
	Freeze                *RecordFreeze              `json:"freeze,omitempty"`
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
	StatusColor    string                `json:"statusColor,omitempty"`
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
type MetricDateRange = viewsmodel.PanoramaMetricDateRange

// WorkloadTimelineDay tells how long one member can work on a calendar day.
type WorkloadTimelineDay struct {
	Date             string `json:"date"`
	Working          bool   `json:"working"`
	AvailableMinutes int    `json:"availableMinutes"`
}

// WorkloadTimelineNodeFilter restricts workload projection for a source to selected workflow nodes.
type WorkloadTimelineNodeFilter = viewsmodel.PanoramaWorkloadTimelineNodeFilter

// WorkloadTimelineDefaults stores saved workload timeline query preferences on a panorama view.
type WorkloadTimelineDefaults = viewsmodel.PanoramaWorkloadTimelineDefaults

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
	Days             []WorkloadTimelineDay    `json:"days"`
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
	DailyMinutes           []int   `json:"dailyMinutes,omitempty"`
	AvailableMinutes       []int   `json:"availableMinutes,omitempty"`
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
	RecordTypeName   string                     `json:"recordTypeName"`
	Kind             string                     `json:"kind"`
	NodeID           string                     `json:"nodeId,omitempty"`
	Name             string                     `json:"name"`
	Status           string                     `json:"status"`
	StatusName       string                     `json:"statusName,omitempty"`
	StatusCategory   string                     `json:"statusCategory"`
	StatusColor      string                     `json:"statusColor,omitempty"`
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
