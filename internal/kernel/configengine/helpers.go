// Package configengine implements pure, SQL-free validation, normalization,
// compilation, diff, import-planning, three-way merge, view validation, and
// simulation engines for project definitions and project templates.
package configengine

import (
	"encoding/json"
	"regexp"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/kernel/formula"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
)

type (
	Error                              = errs.Error
	AutomationAction                   = automationcontract.AutomationAction
	AutomationCollectionFilter         = automationcontract.AutomationCollectionFilter
	AutomationCollectionSchedule       = automationcontract.AutomationCollectionSchedule
	AutomationCondition                = automationcontract.AutomationCondition
	AutomationDeadline                 = automationcontract.AutomationDeadline
	AutomationDeadlineRecurrence       = automationcontract.AutomationDeadlineRecurrence
	AutomationDwell                    = automationcontract.AutomationDwell
	AutomationNotificationRecipient    = automationcontract.AutomationNotificationRecipient
	AutomationSchedule                 = automationcontract.AutomationSchedule
	AutomationTemplate                 = automationcontract.AutomationTemplate
	AutomationTrigger                  = automationcontract.AutomationTrigger
	BusinessLine                       = definitioncontract.BusinessLine
	BusinessLineDefinition             = definitioncontract.BusinessLineDefinition
	BusinessLineDirectory              = definitioncontract.BusinessLineDirectory
	BusinessLineFilter                 = viewscontract.BusinessLineFilter
	CompoundFieldChild                 = configmodel.CompoundFieldChild
	ConfigurationIssue                 = configmodel.ConfigurationIssue
	CrossSpaceRelatedViewFilter        = crossspacecontract.CrossSpaceRelatedViewFilter
	Field                              = configmodel.Field
	FieldHelpLink                      = configmodel.FieldHelpLink
	FormulaDefinition                  = configmodel.FormulaDefinition
	FormulaExpression                  = configmodel.FormulaExpression
	MetricChartDisplay                 = viewscontract.MetricChartDisplay
	MetricChartPivot                   = viewscontract.MetricChartPivot
	MetricChartRef                     = notificationcontract.MetricChartRef
	MetricChartSort                    = viewscontract.MetricChartSort
	Module                             = configmodel.Module
	NodeAssigneeDefaultRule            = configmodel.NodeAssigneeDefaultRule
	NodeAssigneeDefaultSource          = configmodel.NodeAssigneeDefaultSource
	NodeAssigneeDefaults               = configmodel.NodeAssigneeDefaults
	NotificationTemplate               = notificationcontract.NotificationTemplate
	Option                             = configmodel.Option
	PanoramaMetricDateRange            = viewscontract.PanoramaMetricDateRange
	PanoramaMetricDimension            = viewscontract.PanoramaMetricDimension
	PanoramaMetricFormula              = viewscontract.PanoramaMetricFormula
	PanoramaMetricFormulaOperand       = viewscontract.PanoramaMetricFormulaOperand
	PanoramaMetricMeasure              = viewscontract.PanoramaMetricMeasure
	PanoramaMetricQueryInput           = viewscontract.PanoramaMetricQueryInput
	ProjectAggregateField              = configmodel.ProjectAggregateField
	ProjectAggregateFieldMapping       = configmodel.ProjectAggregateFieldMapping
	ProjectBusinessLineForm            = configmodel.ProjectBusinessLineForm
	ProjectConfig                      = configmodel.ProjectConfig
	ProjectCrossProjectDateRuleBinding = planningcontract.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRulePreset  = configmodel.ProjectCrossProjectDateRulePreset
	ProjectCrossProjectDateRuleSlot    = planningcontract.ProjectCrossProjectDateRuleSlot
	ProjectCrossSpaceFieldDefinition   = crossspacecontract.ProjectCrossSpaceFieldDefinition
	ProjectDefinition                  = configmodel.ProjectDefinition
	ProjectDefinitionDraft             = configmodel.ProjectDefinitionDraft
	ProjectDefinitionPublishChange     = configmodel.ProjectDefinitionPublishChange
	ProjectDefinitionReleaseChange     = configmodel.ProjectDefinitionReleaseChange
	ProjectDetailFormVariant           = configmodel.ProjectDetailFormVariant
	ProjectDetailLayout                = configmodel.ProjectDetailLayout
	ProjectDetailLayoutGroup           = configmodel.ProjectDetailLayoutGroup
	ProjectDetailLayoutTab             = configmodel.ProjectDetailLayoutTab
	ProjectDetailMetricChart           = configmodel.ProjectDetailMetricChart
	ProjectDetailMetricSource          = configmodel.ProjectDetailMetricSource
	ProjectDetailRelatedView           = configmodel.ProjectDetailRelatedView
	ProjectDetailRelatedViewSource     = configmodel.ProjectDetailRelatedViewSource
	ProjectField                       = configmodel.ProjectField
	ProjectFieldBinding                = configmodel.ProjectFieldBinding
	ProjectForm                        = configmodel.ProjectForm
	ProjectFormCondition               = configmodel.ProjectFormCondition
	ProjectFormField                   = configmodel.ProjectFormField
	ProjectHierarchyTree               = configmodel.ProjectHierarchyTree
	ProjectHierarchyTreeLevel          = configmodel.ProjectHierarchyTreeLevel
	ProjectNodeActivityDependency      = configmodel.ProjectNodeActivityDependency
	ProjectNodeConclusion              = configmodel.ProjectNodeConclusion
	ProjectNodeConclusionOption        = configmodel.ProjectNodeConclusionOption
	ProjectNodeConclusionRule          = configmodel.ProjectNodeConclusionRule
	ProjectNodeCondition               = configmodel.ProjectNodeCondition
	ProjectNodeEdge                    = configmodel.ProjectNodeEdge
	ProjectNodeFlow                    = configmodel.ProjectNodeFlow
	ProjectNodeResource                = configmodel.ProjectNodeResource
	ProjectNodeReviewIssues            = configmodel.ProjectNodeReviewIssues
	ProjectNodeScheduleRule            = configmodel.ProjectNodeScheduleRule
	ProjectPlanDeliverableGeneration   = configmodel.ProjectPlanDeliverableGeneration
	ProjectPlanDeliverableRelation     = configmodel.ProjectPlanDeliverableRelation
	ProjectPlanDeliverables            = configmodel.ProjectPlanDeliverables
	ProjectPlanDraftPermissions        = configmodel.ProjectPlanDraftPermissions
	ProjectRelatedViewCollaborators    = configmodel.ProjectRelatedViewCollaborators
	ProjectRelatedViewColumn           = configmodel.ProjectRelatedViewColumn
	ProjectRelatedViewColumnMapping    = configmodel.ProjectRelatedViewColumnMapping
	ProjectRelatedViewNamePart         = configmodel.ProjectRelatedViewNamePart
	ProjectReviewElementDefinition     = configmodel.ProjectReviewElementDefinition
	ProjectReviewElementOverrides      = configmodel.ProjectReviewElementOverrides
	ProjectRoleDefinition              = configmodel.ProjectRoleDefinition
	ProjectRollup                      = configmodel.ProjectRollup
	ProjectRollupHop                   = configmodel.ProjectRollupHop
	ProjectTaskResource                = configmodel.ProjectTaskResource
	ProjectTemplateImportItem          = configmodel.ProjectTemplateImportItem
	ProjectTemplateImportReference     = configmodel.ProjectTemplateImportReference
	ProjectTemplateImportRename        = configmodel.ProjectTemplateImportRename
	ProjectTemplateRelease             = configmodel.ProjectTemplateRelease
	ProjectTemplateSharedView          = configmodel.TemplateViewSnapshot
	ProjectTemplateUpgradeChange       = configmodel.ProjectTemplateUpgradeChange
	ProjectTreeViewLevel               = viewscontract.ProjectTreeViewLevel
	ProjectTreeViewSettings            = viewscontract.ProjectTreeViewSettings
	ProjectViewScheduleLevel           = viewscontract.ProjectViewScheduleLevel
	ProjectViewScheduleNodeFilter      = viewscontract.ProjectViewScheduleNodeFilter
	ProjectViewScheduleSettings        = viewscontract.ProjectViewScheduleSettings
	ProjectWorkItemType                = configmodel.ProjectWorkItemType
	ProjectWorkflow                    = configmodel.ProjectWorkflow
	ProjectWorkflowNode                = configmodel.ProjectWorkflowNode
	ProjectWorkflowTransition          = configmodel.ProjectWorkflowTransition
	Record                             = workitemcontract.Record
	RecordFlowSnapshot                 = workitemcontract.RecordFlowSnapshot
	RecordFormulaSort                  = viewscontract.RecordFormulaSort
	RecordNodeActionInput              = workitemcontract.RecordNodeActionInput
	RecordNodeAttempt                  = configmodel.RecordNodeAttempt
	RecordNodeConclusion               = configmodel.RecordNodeConclusion
	RecordNodeConclusionEvidence       = workitemcontract.RecordNodeConclusionEvidence
	RecordNodeGraph                    = workitemcontract.RecordNodeGraph
	RecordNodeState                    = workitemcontract.RecordNodeState
	RecordNumberSeries                 = configmodel.RecordNumberSeries
	RecordQueryFilter                  = viewscontract.RecordQueryFilter
	RecordRelatedViewColumn            = workitemcontract.RecordRelatedViewColumn
	RecordRelatedViewOperations        = viewscontract.RecordRelatedViewOperations
	RecordRelatedViewQuery             = workitemcontract.RecordRelatedViewQuery
	RecordTransitionForm               = configmodel.RecordTransitionForm
	Relation                           = configmodel.Relation
	ReuseComponentMapping              = configmodel.ReuseComponentMapping
	RoleAppearanceGroup                = configmodel.RoleAppearanceGroup
	RoleAppearancePolicy               = configmodel.RoleAppearancePolicy
	RoleDefaultRule                    = configmodel.RoleDefaultRule
	SaveProjectTemplateDraftInput      = configmodel.SaveProjectTemplateDraftInput
	SavedView                          = viewscontract.SavedView
	Schedule                           = planningcontract.Schedule
	TaskTemplate                       = configmodel.TaskTemplate
	TaskTemplateCreateCondition        = configmodel.TaskTemplateCreateCondition
	TaskTemplateInitialLink            = configmodel.TaskTemplateInitialLink
	TaskTemplateItem                   = configmodel.TaskTemplateItem
	TaskTemplateNodeDependency         = configmodel.TaskTemplateNodeDependency
	TaskTemplateScheduleEndpoint       = configmodel.TaskTemplateScheduleEndpoint
	TaskTemplateScheduleRule           = configmodel.TaskTemplateScheduleRule
	TemplateBundle                     = configmodel.TemplateBundle
	TemplatePublicationLocation        = configmodel.TemplatePublicationLocation
	TemplateSimulationInput            = configmodel.TemplateSimulationInput
	TemplateSimulationResult           = configmodel.TemplateSimulationResult
	TemplateSimulationStep             = configmodel.TemplateSimulationStep
	TemplateSimulationStepResult       = configmodel.TemplateSimulationStepResult
	TemplateViewSnapshot               = configmodel.TemplateViewSnapshot
	Type                               = configmodel.Type
	ViewInput                          = viewscontract.ViewInput
	WorkItemActionPolicy               = configmodel.WorkItemActionPolicy
	WorkItemActionRule                 = configmodel.WorkItemActionRule
	WorkItemManagerAudience            = configmodel.WorkItemManagerAudience
	WorkItemOverallSchedule            = configmodel.WorkItemOverallSchedule
	WorkItemRelatedParticipant         = configmodel.WorkItemRelatedParticipant
	WorkItemVisibilityCondition        = configmodel.WorkItemVisibilityCondition
	WorkItemVisibilityRule             = configmodel.WorkItemVisibilityRule
	Workflow                           = configmodel.Workflow
	WorkflowSelectionRule              = configmodel.WorkflowSelectionRule
	WorkflowStatus                     = configmodel.WorkflowStatus
	WorkflowTransition                 = configmodel.WorkflowTransition
)

const (
	AttachmentFieldKind           = workitemcontract.AttachmentFieldKind
	FormulaFieldKind              = formula.FieldKind
	MaxProjectDefinitionBytes     = 1 << 20
	MaxProjectRoleDefaultBindings = 200
	MaxProjectRoleDefaultMembers  = 50
	MaxRecordPlanWorkdays         = planningcontract.MaxRecordPlanWorkdays
	RecordLinkOutbound            = "outbound"
	RecordLinkInbound             = "inbound"
	WorkItemTypeDisabledCode      = "work_item_type_disabled"
	TaskDependencyFinishToStart   = planningcontract.TaskDependencyFinishToStart
	TaskDependencyFinishToFinish  = planningcontract.TaskDependencyFinishToFinish
	NodeInactive                  = workitemcontract.NodeInactive
	NodeWaiting                   = workitemcontract.NodeWaiting
	NodeActive                    = workitemcontract.NodeActive
	NodeCompleted                 = workitemcontract.NodeCompleted
	NodeSkipped                   = workitemcontract.NodeSkipped
)

var (
	configIdentifier         = validate.ConfigIdentifierPattern
	recordNumberSeriesPrefix = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,11}$`)
)

func invalid(code, message string) error   { return errs.Invalid(code, message) }
func missing(code, message string) error   { return errs.NotFound(code, message) }
func conflict(code, message string) error  { return errs.Conflict(code, message) }
func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func configText(value string, max int) bool           { return validate.ConfigText(value, max) }
func validDefinitionIDs(ids []string, limit int) bool { return validate.ValidDefinitionIDs(ids, limit) }
func indexBy[T any](items []T, id func(T) string) map[string]T {
	return validate.IndexBy(items, id)
}
func sliceOrEmpty[T any](items []T) []T { return validate.SliceOrEmpty(items) }

func sameDefinition(a, b any) bool { return workitemcontract.SameDefinition(a, b) }

func workItemTypeDisabled() error {
	return conflict(WorkItemTypeDisabledCode, "该工作项类型已停用，不能创建新工作项")
}

func fieldWriteForbidden() error {
	return forbidden("field_write_forbidden", "当前成员没有该字段的编辑权限")
}

func normalizePresetScheduleLink(value *bool) *bool {
	if planningcontract.ScheduleLinkEnabled(value) {
		return nil
	}
	cloned := *value
	return &cloned
}

func formulaFieldSpecs(fields map[string]Field) map[string]formula.FieldSpec {
	specs := make(map[string]formula.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formula.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

func validSystemUUID(id string) bool {
	return workitemcontract.ValidWorkItemID(id)
}

func validPlanningTeamID(id string) bool {
	return validSystemUUID(id)
}

func validNotificationChannelID(id string) bool {
	return validSystemUUID(id)
}

// ProjectPublicationIssueVisitor receives publication issues and returns true to stop.
type ProjectPublicationIssueVisitor func(error, TemplatePublicationLocation) (stop bool)

func normalizeRecordTitle(title string) (string, error) {
	return workitemcontract.NormalizeTitle(title)
}

func validateRecordField(field Field, raw json.RawMessage) error {
	return workitemcontract.ValidateRecordFieldValue(field, raw)
}
