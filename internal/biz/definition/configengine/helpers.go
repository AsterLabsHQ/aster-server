// Package configengine implements pure, SQL-free validation, normalization,
// compilation, diff, import-planning, three-way merge, view validation, and
// simulation engines for project definitions and project templates.
package configengine

import (
	"encoding/json"
	"regexp"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type (
	Error                              = errs.Error
	AutomationAction                   = automationmodel.AutomationAction
	AutomationCollectionFilter         = automationmodel.AutomationCollectionFilter
	AutomationCollectionSchedule       = automationmodel.AutomationCollectionSchedule
	AutomationCondition                = automationmodel.AutomationCondition
	AutomationDeadline                 = automationmodel.AutomationDeadline
	AutomationDeadlineRecurrence       = automationmodel.AutomationDeadlineRecurrence
	AutomationDwell                    = automationmodel.AutomationDwell
	AutomationNotificationRecipient    = automationmodel.AutomationNotificationRecipient
	AutomationSchedule                 = automationmodel.AutomationSchedule
	AutomationTemplate                 = automationmodel.AutomationTemplate
	AutomationTrigger                  = automationmodel.AutomationTrigger
	BusinessLine                       = definitionmodel.BusinessLine
	BusinessLineDefinition             = definitionmodel.BusinessLineDefinition
	BusinessLineDirectory              = definitionmodel.BusinessLineDirectory
	BusinessLineFilter                 = viewsmodel.BusinessLineFilter
	CompoundFieldChild                 = configmodel.CompoundFieldChild
	ConfigurationIssue                 = configmodel.ConfigurationIssue
	CrossSpaceRelatedViewFilter        = crossspacemodel.CrossSpaceRelatedViewFilter
	Field                              = configmodel.Field
	FieldHelpLink                      = configmodel.FieldHelpLink
	FormulaDefinition                  = configmodel.FormulaDefinition
	FormulaExpression                  = configmodel.FormulaExpression
	MetricChartDisplay                 = viewsmodel.MetricChartDisplay
	MetricChartPivot                   = viewsmodel.MetricChartPivot
	MetricChartRef                     = notificationmodel.MetricChartRef
	MetricChartSort                    = viewsmodel.MetricChartSort
	Module                             = configmodel.Module
	NodeAssigneeDefaultRule            = configmodel.NodeAssigneeDefaultRule
	NodeAssigneeDefaultSource          = configmodel.NodeAssigneeDefaultSource
	NodeAssigneeDefaults               = configmodel.NodeAssigneeDefaults
	NotificationTemplate               = notificationmodel.NotificationTemplate
	NumberFormat                       = configmodel.NumberFormat
	Option                             = configmodel.Option
	PanoramaMetricDateRange            = viewsmodel.PanoramaMetricDateRange
	PanoramaMetricDimension            = viewsmodel.PanoramaMetricDimension
	PanoramaMetricFormula              = viewsmodel.PanoramaMetricFormula
	PanoramaMetricFormulaOperand       = viewsmodel.PanoramaMetricFormulaOperand
	PanoramaMetricMeasure              = viewsmodel.PanoramaMetricMeasure
	PanoramaMetricQueryInput           = viewsmodel.PanoramaMetricQueryInput
	ProjectAggregateField              = configmodel.ProjectAggregateField
	ProjectAggregateFieldMapping       = configmodel.ProjectAggregateFieldMapping
	ProjectBusinessLineForm            = configmodel.ProjectBusinessLineForm
	ProjectConfig                      = configmodel.ProjectConfig
	ProjectCrossProjectDateRuleBinding = planningmodel.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRulePreset  = configmodel.ProjectCrossProjectDateRulePreset
	ProjectCrossProjectDateRuleSlot    = planningmodel.ProjectCrossProjectDateRuleSlot
	ProjectCrossSpaceFieldDefinition   = crossspacemodel.ProjectCrossSpaceFieldDefinition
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
	ProjectTreeViewLevel               = viewsmodel.ProjectTreeViewLevel
	ProjectTreeViewSettings            = viewsmodel.ProjectTreeViewSettings
	ProjectViewScheduleLevel           = viewsmodel.ProjectViewScheduleLevel
	ProjectViewScheduleNodeFilter      = viewsmodel.ProjectViewScheduleNodeFilter
	ProjectViewScheduleSettings        = viewsmodel.ProjectViewScheduleSettings
	ProjectWorkItemType                = configmodel.ProjectWorkItemType
	ProjectWorkflow                    = configmodel.ProjectWorkflow
	ProjectWorkflowNode                = configmodel.ProjectWorkflowNode
	ProjectWorkflowTransition          = configmodel.ProjectWorkflowTransition
	Record                             = workitemmodel.Record
	RecordFlowSnapshot                 = workitemmodel.RecordFlowSnapshot
	RecordFormulaSort                  = viewsmodel.RecordFormulaSort
	RecordFieldSort                    = viewsmodel.RecordFieldSort
	RecordNodeActionInput              = workitemmodel.RecordNodeActionInput
	RecordNodeAttempt                  = configmodel.RecordNodeAttempt
	RecordNodeConclusion               = configmodel.RecordNodeConclusion
	RecordNodeConclusionEvidence       = workitemmodel.RecordNodeConclusionEvidence
	RecordNodeGraph                    = workitemmodel.RecordNodeGraph
	RecordNodeState                    = workitemmodel.RecordNodeState
	RecordNumberSeries                 = configmodel.RecordNumberSeries
	RecordQueryFilter                  = viewsmodel.RecordQueryFilter
	RelativeDateRange                  = viewsmodel.RelativeDateRange
	RecordRelatedViewColumn            = workitemmodel.RecordRelatedViewColumn
	RecordRelatedViewOperations        = viewsmodel.RecordRelatedViewOperations
	RecordRelatedViewQuery             = workitemmodel.RecordRelatedViewQuery
	RecordTransitionForm               = configmodel.RecordTransitionForm
	Relation                           = configmodel.Relation
	ReuseComponentMapping              = configmodel.ReuseComponentMapping
	RoleAppearanceGroup                = configmodel.RoleAppearanceGroup
	RoleAppearancePolicy               = configmodel.RoleAppearancePolicy
	RoleDefaultRule                    = configmodel.RoleDefaultRule
	SaveProjectTemplateDraftInput      = configmodel.SaveProjectTemplateDraftInput
	SavedView                          = viewsmodel.SavedView
	Schedule                           = planningmodel.Schedule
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
	SprintSettings                     = configmodel.SprintSettings
	TerminationReason                  = configmodel.TerminationReason
	Type                               = configmodel.Type
	ViewInput                          = viewsmodel.ViewInput
	ViewQuickFilter                    = viewsmodel.ViewQuickFilter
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
	AttachmentFieldKind           = workitemmodel.AttachmentFieldKind
	FormulaFieldKind              = formulaexpr.FieldKind
	MaxProjectDefinitionBytes     = 1 << 20
	MaxProjectRoleDefaultBindings = 200
	MaxProjectRoleDefaultMembers  = 50
	MaxRecordPlanWorkdays         = planningmodel.MaxRecordPlanWorkdays
	RecordLinkOutbound            = "outbound"
	RecordLinkInbound             = "inbound"
	WorkItemTypeDisabledCode      = "work_item_type_disabled"
	TaskDependencyFinishToStart   = planningmodel.TaskDependencyFinishToStart
	TaskDependencyFinishToFinish  = planningmodel.TaskDependencyFinishToFinish
	NodeInactive                  = workitemmodel.NodeInactive
	NodeWaiting                   = workitemmodel.NodeWaiting
	NodeActive                    = workitemmodel.NodeActive
	NodeCompleted                 = workitemmodel.NodeCompleted
	NodeSkipped                   = workitemmodel.NodeSkipped
)

var (
	configIdentifier         = validate.ConfigIdentifierPattern
	recordNumberSeriesPrefix = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,11}$`)
)

func invalid(code, message string) error { return errs.Invalid(code, message) }

func missing(code, message string) error { return errs.NotFound(code, message) }

func conflict(code, message string) error { return errs.Conflict(code, message) }

func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func configText(value string, max int) bool { return validate.ConfigText(value, max) }

func validDefinitionIDs(ids []string, limit int) bool { return validate.ValidDefinitionIDs(ids, limit) }

func indexBy[T any](items []T, id func(T) string) map[string]T {
	return validate.IndexBy(items, id)
}

func sliceOrEmpty[T any](items []T) []T { return validate.SliceOrEmpty(items) }

func sameDefinition(a, b any) bool { return workitemmodel.SameDefinition(a, b) }

func workItemTypeDisabled() error {
	return conflict(WorkItemTypeDisabledCode, "该工作项类型已停用，不能创建新工作项")
}

func fieldWriteForbidden() error {
	return forbidden("field_write_forbidden", "当前成员没有该字段的编辑权限")
}

func normalizePresetScheduleLink(value *bool) *bool {
	if planningmodel.ScheduleLinkEnabled(value) {
		return nil
	}
	cloned := *value
	return &cloned
}

func formulaFieldSpecs(fields map[string]Field) map[string]formulaexpr.FieldSpec {
	specs := make(map[string]formulaexpr.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formulaexpr.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

func validSystemUUID(id string) bool {
	return workitemmodel.ValidWorkItemID(id)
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
	return workitemmodel.NormalizeTitle(title)
}

func validateRecordField(field Field, raw json.RawMessage) error {
	return workitemmodel.ValidateRecordFieldValue(field, raw)
}
