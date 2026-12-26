// Package panorama provides read-only queries for panorama views,
// panorama/space workload timelines, workload navigation, and workload source options.
package panorama

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// ViewOperations specifies mapped-column filtering, sorting, and grouping for a panorama view.
type ViewOperations struct {
	Bindings      viewsmodel.ColumnBindings        `json:"-"`
	Filter        *panoramaquery.RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID  string                           `json:"sortColumnId,omitempty"`
	SortDirection string                           `json:"sortDirection,omitempty"`
	GroupColumnID string                           `json:"groupColumnId,omitempty"`
}

func (operations ViewOperations) active() bool {
	return operations.Filter != nil || operations.SortColumnID != "" || operations.GroupColumnID != ""
}

// Shared view, column, and option representations.

// ViewSource identifies one (project, work item type) source and optional filter.
type (
	ViewSource = viewsmodel.PanoramaViewSource
	viewSource = ViewSource
)

// ViewColumnMapping maps a panorama or cross-project column to a project type field.
type (
	ViewColumnMapping = viewsmodel.PanoramaViewColumnMapping
	viewColumnMapping = ViewColumnMapping
)

// ViewColumn defines one mapped column on a panorama or cross-project source.
type (
	ViewColumn = viewsmodel.PanoramaViewColumn
	viewColumn = ViewColumn
)

// ViewRecordRef identifies a (project, record) pair in a fixed panorama view.
type ViewRecordRef struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type viewRecordRef = ViewRecordRef

type storedPanoramaViewSettings struct {
	DefaultBindings             viewsmodel.ColumnBindings               `json:"defaultBindings,omitempty"`
	Name                        string                                  `json:"name"`
	SpaceID                     string                                  `json:"spaceId"`
	Visibility                  string                                  `json:"visibility"`
	Scope                       string                                  `json:"scope,omitempty"`
	Sort                        string                                  `json:"sort"`
	Sources                     []viewSource                            `json:"sources,omitempty"`
	Columns                     []viewColumn                            `json:"columns,omitempty"`
	DefaultOperations           *ViewOperations                         `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults    *panoramaquery.WorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
	ColumnKinds                 map[string]string                       `json:"columnKinds,omitempty"`
	WorkloadNavigationPublished bool                                    `json:"workloadNavigationPublished,omitempty"`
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
	WorkloadTimelineDefaults    *panoramaquery.WorkloadTimelineDefaults
	ColumnKinds                 map[string]string
	WorkloadNavigationPublished bool
}

// OptionDef describes one select/multi-select option on a work item field.
type OptionDef struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Disabled bool   `json:"disabled,omitempty"`
	ParentID string `json:"parentId,omitempty"`
}

func optionParentMap(options []OptionDef) map[string]string {
	var parents map[string]string
	for _, opt := range options {
		if opt.ParentID == "" {
			continue
		}
		if parents == nil {
			parents = make(map[string]string)
		}
		parents[opt.ID] = opt.ParentID
	}
	return parents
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
		return panoramaquery.NodeAssigneeModeRoleLinked
	}
	return node.AssigneeMode
}

func effectiveNodeScheduleMode(node workflowNode) string {
	if node.ScheduleMode == "" {
		return panoramaquery.NodeScheduleModeNodeTotal
	}
	return node.ScheduleMode
}

func recordNodeSupportsPersonalPlan(node workflowNode) bool {
	return node.Completion != panoramaquery.AutomaticNodeCompletion && !node.Milestone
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

type projectRollup = configmodel.ProjectRollup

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
	Revision             int64                              `json:"revision"`
	WorkingWeekdays      []int                              `json:"workingWeekdays"`
	HolidayRegion        string                             `json:"holidayRegion,omitempty"`
	Rules                []workCalendarRule                 `json:"rules"`
	StandardDailyMinutes int                                `json:"standardDailyMinutes"`
	holidays             *planningbiz.RegionalHolidayLookup `json:"-"`
}
