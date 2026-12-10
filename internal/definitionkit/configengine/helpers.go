// Package configengine implements pure, SQL-free validation, normalization,
// compilation, diff, import-planning, three-way merge, view validation, and
// simulation engines for project definitions and project templates.
package configengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/formulakit"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

type (
	Error                              = errs.Error
	AutomationAction                   = automationkit.AutomationAction
	AutomationCollectionFilter         = automationkit.AutomationCollectionFilter
	AutomationCollectionSchedule       = automationkit.AutomationCollectionSchedule
	AutomationCondition                = automationkit.AutomationCondition
	AutomationDeadline                 = automationkit.AutomationDeadline
	AutomationDeadlineRecurrence       = automationkit.AutomationDeadlineRecurrence
	AutomationDwell                    = automationkit.AutomationDwell
	AutomationNotificationRecipient    = automationkit.AutomationNotificationRecipient
	AutomationSchedule                 = automationkit.AutomationSchedule
	AutomationTemplate                 = automationkit.AutomationTemplate
	AutomationTrigger                  = automationkit.AutomationTrigger
	BusinessLine                       = definitionkit.BusinessLine
	BusinessLineDefinition             = definitionkit.BusinessLineDefinition
	BusinessLineDirectory              = definitionkit.BusinessLineDirectory
	BusinessLineFilter                 = viewskit.BusinessLineFilter
	CompoundFieldChild                 = configmodel.CompoundFieldChild
	ConfigurationIssue                 = configmodel.ConfigurationIssue
	CrossSpaceRelatedViewFilter        = crossspacekit.CrossSpaceRelatedViewFilter
	Field                              = configmodel.Field
	FieldHelpLink                      = configmodel.FieldHelpLink
	FormulaDefinition                  = configmodel.FormulaDefinition
	FormulaExpression                  = configmodel.FormulaExpression
	MetricChartDisplay                 = viewskit.MetricChartDisplay
	MetricChartPivot                   = viewskit.MetricChartPivot
	MetricChartRef                     = notificationkit.MetricChartRef
	MetricChartSort                    = viewskit.MetricChartSort
	Module                             = configmodel.Module
	NodeAssigneeDefaultRule            = configmodel.NodeAssigneeDefaultRule
	NodeAssigneeDefaultSource          = configmodel.NodeAssigneeDefaultSource
	NodeAssigneeDefaults               = configmodel.NodeAssigneeDefaults
	NotificationTemplate               = notificationkit.NotificationTemplate
	Option                             = configmodel.Option
	PanoramaMetricDateRange            = viewskit.PanoramaMetricDateRange
	PanoramaMetricDimension            = viewskit.PanoramaMetricDimension
	PanoramaMetricFormula              = viewskit.PanoramaMetricFormula
	PanoramaMetricFormulaOperand       = viewskit.PanoramaMetricFormulaOperand
	PanoramaMetricMeasure              = viewskit.PanoramaMetricMeasure
	PanoramaMetricQueryInput           = viewskit.PanoramaMetricQueryInput
	ProjectAggregateField              = configmodel.ProjectAggregateField
	ProjectAggregateFieldMapping       = configmodel.ProjectAggregateFieldMapping
	ProjectBusinessLineForm            = configmodel.ProjectBusinessLineForm
	ProjectConfig                      = configmodel.ProjectConfig
	ProjectCrossProjectDateRuleBinding = planningkit.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRulePreset  = configmodel.ProjectCrossProjectDateRulePreset
	ProjectCrossProjectDateRuleSlot    = planningkit.ProjectCrossProjectDateRuleSlot
	ProjectCrossSpaceFieldDefinition   = crossspacekit.ProjectCrossSpaceFieldDefinition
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
	ProjectTreeViewLevel               = viewskit.ProjectTreeViewLevel
	ProjectTreeViewSettings            = viewskit.ProjectTreeViewSettings
	ProjectViewScheduleLevel           = viewskit.ProjectViewScheduleLevel
	ProjectViewScheduleNodeFilter      = viewskit.ProjectViewScheduleNodeFilter
	ProjectViewScheduleSettings        = viewskit.ProjectViewScheduleSettings
	ProjectWorkItemType                = configmodel.ProjectWorkItemType
	ProjectWorkflow                    = configmodel.ProjectWorkflow
	ProjectWorkflowNode                = configmodel.ProjectWorkflowNode
	ProjectWorkflowTransition          = configmodel.ProjectWorkflowTransition
	Record                             = workitemkit.Record
	RecordFlowSnapshot                 = workitemkit.RecordFlowSnapshot
	RecordFormulaSort                  = viewskit.RecordFormulaSort
	RecordNodeActionInput              = workitemkit.RecordNodeActionInput
	RecordNodeAttempt                  = configmodel.RecordNodeAttempt
	RecordNodeConclusion               = configmodel.RecordNodeConclusion
	RecordNodeConclusionEvidence       = workitemkit.RecordNodeConclusionEvidence
	RecordNodeGraph                    = workitemkit.RecordNodeGraph
	RecordNodeState                    = workitemkit.RecordNodeState
	RecordNumberSeries                 = configmodel.RecordNumberSeries
	RecordQueryFilter                  = viewskit.RecordQueryFilter
	RecordRelatedViewColumn            = workitemkit.RecordRelatedViewColumn
	RecordRelatedViewOperations        = viewskit.RecordRelatedViewOperations
	RecordRelatedViewQuery             = workitemkit.RecordRelatedViewQuery
	RecordTransitionForm               = configmodel.RecordTransitionForm
	Relation                           = configmodel.Relation
	ReuseComponentMapping              = configmodel.ReuseComponentMapping
	RoleAppearanceGroup                = configmodel.RoleAppearanceGroup
	RoleAppearancePolicy               = configmodel.RoleAppearancePolicy
	RoleDefaultRule                    = configmodel.RoleDefaultRule
	SaveProjectTemplateDraftInput      = configmodel.SaveProjectTemplateDraftInput
	SavedView                          = viewskit.SavedView
	Schedule                           = planningkit.Schedule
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
	ViewInput                          = viewskit.ViewInput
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
	AttachmentFieldKind           = workitemkit.AttachmentFieldKind
	FormulaFieldKind              = formulakit.FieldKind
	MaxProjectDefinitionBytes     = 1 << 20
	MaxProjectRoleDefaultBindings = 200
	MaxProjectRoleDefaultMembers  = 50
	MaxRecordPlanWorkdays         = planningkit.MaxRecordPlanWorkdays
	RecordLinkOutbound            = "outbound"
	RecordLinkInbound             = "inbound"
	WorkItemTypeDisabledCode      = "work_item_type_disabled"
	TaskDependencyFinishToStart   = planningkit.TaskDependencyFinishToStart
	TaskDependencyFinishToFinish  = planningkit.TaskDependencyFinishToFinish
	NodeInactive                  = workitemkit.NodeInactive
	NodeWaiting                   = workitemkit.NodeWaiting
	NodeActive                    = workitemkit.NodeActive
	NodeCompleted                 = workitemkit.NodeCompleted
	NodeSkipped                   = workitemkit.NodeSkipped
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

func sameDefinition(a, b any) bool { return workitemkit.SameDefinition(a, b) }

func workItemTypeDisabled() error {
	return conflict(WorkItemTypeDisabledCode, "该工作项类型已停用，不能创建新工作项")
}

func fieldWriteForbidden() error {
	return forbidden("field_write_forbidden", "当前成员没有该字段的编辑权限")
}

func RecordQueryChecksum(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func normalizePresetScheduleLink(value *bool) *bool {
	if planningkit.ScheduleLinkEnabled(value) {
		return nil
	}
	cloned := *value
	return &cloned
}

func formulaFieldSpecs(fields map[string]Field) map[string]formulakit.FieldSpec {
	specs := make(map[string]formulakit.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formulakit.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

func validSystemUUID(id string) bool {
	return workitemkit.ValidWorkItemID(id)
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
	return workitemkit.NormalizeTitle(title)
}

func validateRecordField(field Field, raw json.RawMessage) error {
	return workitemkit.ValidateRecordFieldValue(field, raw)
}
