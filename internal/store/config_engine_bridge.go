package store

import (
	"encoding/json"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

// Type aliases, constants, and 1-line delegations to internal/definitionkit/configengine
// for legacy store modules that have not yet migrated out of internal/store.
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

func workflowStatusCategory(statuses []WorkflowStatus, id string) string {
	for _, status := range statuses {
		if status.ID == id {
			return status.Category
		}
	}
	return ""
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

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

func cloneWorkItemOverallSchedule(schedule *WorkItemOverallSchedule) *WorkItemOverallSchedule {
	return configengine.CloneWorkItemOverallSchedule(schedule)
}

func cloneWorkItemVisibilityRules(rules []WorkItemVisibilityRule) []WorkItemVisibilityRule {
	return configengine.CloneWorkItemVisibilityRules(rules)
}

func resolveProjectNodeResources(definition *ProjectDefinition) {
	configengine.ResolveProjectNodeResources(definition)
}

func crossSpaceFlowAutomaticNode(node ProjectWorkflowNode) bool {
	return configengine.CrossSpaceFlowAutomaticNode(node)
}

func validProjectAutomaticNode(node ProjectWorkflowNode) bool {
	return configengine.ValidProjectAutomaticNode(node)
}

func effectiveNodeAssigneeMode(node ProjectWorkflowNode) string {
	return configengine.EffectiveNodeAssigneeMode(node)
}

func effectiveNodeScheduleMode(node ProjectWorkflowNode) string {
	return configengine.EffectiveNodeScheduleMode(node)
}

func fieldValueReferencesMembers(field Field, value json.RawMessage) bool {
	return configengine.FieldValueReferencesMembers(field, value)
}

func isRelatedViewAggregateColumn(column ProjectRelatedViewColumn) bool {
	return configengine.IsRelatedViewAggregateColumn(column)
}

func projectAggregateFieldsByID(fields []ProjectAggregateField) map[string]ProjectAggregateField {
	return configengine.ProjectAggregateFieldsByID(fields)
}

func projectFormConditionMatches(condition *ProjectFormCondition, values map[string]json.RawMessage) bool {
	return workitemkit.ProjectFormConditionMatches(condition, values)
}

func relatedTreeViewInput(view ProjectDetailRelatedView, typeID string) ViewInput {
	return configengine.RelatedTreeViewInput(view, typeID)
}

func relatedViewEndpoint(source ProjectDetailRelatedViewSource, relation Relation) (string, string) {
	return configengine.RelatedViewEndpoint(source, relation)
}

func relatedViewFilterField(kind string, options []Option) recordFilterField {
	f := configengine.RelatedViewFilterField(kind, options)
	return recordFilterField{kind: f.Kind, options: f.Options}
}

func resolveProjectRelatedViewAggregateColumns(view ProjectDetailRelatedView, anchorTypeID string,
	relations map[string]Relation, aggregateFields map[string]ProjectAggregateField,
) (ProjectDetailRelatedView, error) {
	return configengine.ResolveProjectRelatedViewAggregateColumns(view, anchorTypeID, relations, aggregateFields)
}

func rollupTerminalTypes(rollup ProjectRollup, types map[string]ProjectWorkItemType, relations map[string]Relation) (map[string]bool, error) {
	return configengine.RollupTerminalTypes(rollup, types, relations)
}

func selectRecordCreationWorkflowForBusinessLine(kind ProjectWorkItemType, explicit string, values map[string]json.RawMessage, businessLineKey string) string {
	return configengine.SelectRecordCreationWorkflowForBusinessLine(kind, explicit, values, businessLineKey)
}

func supportsRelatedViewField(kind string) bool {
	return configengine.SupportsRelatedViewField(kind)
}
