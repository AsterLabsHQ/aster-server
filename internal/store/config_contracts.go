package store

import (
	"encoding/json"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/workitemkit"
)

type ProjectCrossSpaceFieldDefinition = configmodel.ProjectCrossSpaceFieldDefinition

type TaskTemplateCatalog struct {
	Items                  []TaskTemplate `json:"items"`
	ConfigRevision         int64          `json:"configRevision"`
	UnavailableTemplateIDs []string       `json:"unavailableTemplateIds,omitempty"`
}

type ApplyTaskTemplateInput struct {
	AnchorDate                            string                                 `json:"anchorDate,omitempty"`
	ScheduleDirection                     string                                 `json:"scheduleDirection,omitempty"`
	ExpectedCalendarRevision              *int64                                 `json:"expectedCalendarRevision,omitempty"`
	AssigneeIDs                           []string                               `json:"assigneeIds,omitempty"`
	ExpectedConfigRevision                *int64                                 `json:"expectedConfigRevision,omitempty"`
	ExpectedRoleDefaultsRevision          *int64                                 `json:"expectedRoleDefaultsRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision *int64                                 `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	ItemAssignments                       map[string]TaskTemplateItemAssignments `json:"itemAssignments,omitempty"`
	ItemValues                            map[string]map[string]json.RawMessage  `json:"itemValues,omitempty"`
}

type CreatedTaskTemplateApplication struct {
	TemplateID string   `json:"templateId"`
	TaskIDs    []string `json:"taskIds"`
}

type ApplyTaskTemplateResult struct {
	Items            []Record `json:"items"`
	CalendarRevision *int64   `json:"calendarRevision,omitempty"`
}

const (
	NodeAssigneeModeRoleLinked = configengine.NodeAssigneeModeRoleLinked
	NodeAssigneeModeDirect     = configengine.NodeAssigneeModeDirect
	NodeAssigneeModeRoleScope  = configengine.NodeAssigneeModeRoleScope

	NodeAssigneeDefaultsFirstMatch = configengine.NodeAssigneeDefaultsFirstMatch
	NodeAssigneeDefaultsUnion      = configengine.NodeAssigneeDefaultsUnion

	NodeScheduleModeNodeTotal = configengine.NodeScheduleModeNodeTotal
	NodeScheduleModePerPerson = configengine.NodeScheduleModePerPerson
	NodeScheduleModeDynamic   = configengine.NodeScheduleModeDynamic

	PlanDeliverableConclusionPassed = configengine.PlanDeliverableConclusionPassed

	ReviewIssuesBlockNone = configengine.ReviewIssuesBlockNone
	ReviewIssuesBlockOpen = configengine.ReviewIssuesBlockOpen

	NodeConclusionPassed             = configengine.NodeConclusionPassed
	NodeConclusionFailed             = configengine.NodeConclusionFailed
	NodeConclusionNeutral            = configengine.NodeConclusionNeutral
	NodeConclusionCommentNone        = configengine.NodeConclusionCommentNone
	NodeConclusionCommentOptional    = configengine.NodeConclusionCommentOptional
	NodeConclusionCommentRequired    = configengine.NodeConclusionCommentRequired
	NodeConclusionOverallRule        = configengine.NodeConclusionOverallRule
	NodeConclusionOverallIndependent = configengine.NodeConclusionOverallIndependent
	NodeConclusionMoreThan           = configengine.NodeConclusionMoreThan
	NodeConclusionAtLeast            = configengine.NodeConclusionAtLeast
	NodeConclusionVeto               = configengine.NodeConclusionVeto
	NodeConclusionUnanimous          = configengine.NodeConclusionUnanimous
	NodeConclusionRuleSourcePersonal = configengine.NodeConclusionRuleSourcePersonal
	NodeConclusionRuleSourceElements = configengine.NodeConclusionRuleSourceElements

	NodeConclusionSourceSingle      = workitemkit.NodeConclusionSourceSingle
	NodeConclusionSourceRule        = workitemkit.NodeConclusionSourceRule
	NodeConclusionSourceIndependent = workitemkit.NodeConclusionSourceIndependent
	NodeConclusionSourceOverride    = workitemkit.NodeConclusionSourceOverride

	automaticNodeCompletion            = configengine.AutomaticNodeCompletion
	compoundFieldKind                  = workitemkit.CompoundFieldKind
	crossSpaceFieldDetail              = configengine.CrossSpaceFieldDetail
	maxProjectHierarchyTreeLevels      = configengine.MaxProjectHierarchyTreeLevels
	maxProjectNodeFlowNodes            = configengine.MaxProjectNodeFlowNodes
	maxRecordHierarchyDepth            = configengine.MaxRecordHierarchyDepth
	projectHierarchyTreeLevelHierarchy = configengine.ProjectHierarchyTreeLevelHierarchy
	projectHierarchyTreeLevelTask      = configengine.ProjectHierarchyTreeLevelTask

	rollupChildrenHop    = configengine.RollupChildrenHop
	rollupCount          = configengine.RollupCount
	rollupDescendantsHop = configengine.RollupDescendantsHop
	rollupReverse        = configengine.RollupReverse
	rollupStatusCount    = configengine.RollupStatusCount
	rollupSum            = configengine.RollupSum
)
