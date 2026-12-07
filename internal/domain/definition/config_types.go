package definition

import (
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
)

type (
	ApplyProjectTemplateUpgradeInput   = configmodel.ApplyProjectTemplateUpgradeInput
	AutomationTemplate                 = configmodel.AutomationTemplate
	CompoundFieldChild                 = configmodel.CompoundFieldChild
	ConfigurationIssue                 = configmodel.ConfigurationIssue
	CreateProjectInput                 = configmodel.CreateProjectInput
	CreateTemplateInput                = configmodel.CreateTemplateInput
	CreateWorkItemTypeReuseInput       = configmodel.CreateWorkItemTypeReuseInput
	CrossSpaceRelatedViewFilter        = configmodel.CrossSpaceRelatedViewFilter
	Field                              = configmodel.Field
	FieldHelpLink                      = configmodel.FieldHelpLink
	FormulaDefinition                  = configmodel.FormulaDefinition
	FormulaExpression                  = configmodel.FormulaExpression
	MetricChartDisplay                 = configmodel.MetricChartDisplay
	Module                             = configmodel.Module
	NodeAssigneeDefaultRule            = configmodel.NodeAssigneeDefaultRule
	NodeAssigneeDefaultSource          = configmodel.NodeAssigneeDefaultSource
	NodeAssigneeDefaults               = configmodel.NodeAssigneeDefaults
	OptionValue                        = configmodel.Option
	PanoramaMetricQueryInput           = configmodel.PanoramaMetricQueryInput
	PreviewProjectDefinitionDraftInput = configmodel.PreviewProjectDefinitionDraftInput
	ProjectAggregateField              = configmodel.ProjectAggregateField
	ProjectAggregateFieldMapping       = configmodel.ProjectAggregateFieldMapping
	ProjectBusinessLineForm            = configmodel.ProjectBusinessLineForm
	ProjectConfig                      = configmodel.ProjectConfig
	ProjectContentInput                = configmodel.ProjectContentInput
	ProjectCreationBusinessLineRouting = configmodel.ProjectCreationBusinessLineRouting
	ProjectCreationDependencies        = configmodel.ProjectCreationDependencies
	ProjectCreationGroupBinding        = configmodel.ProjectCreationGroupBinding
	ProjectCreationPreview             = configmodel.ProjectCreationPreview
	ProjectCreationRoutingBinding      = configmodel.ProjectCreationRoutingBinding
	ProjectCrossProjectDateRuleBinding = configmodel.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRulePreset  = configmodel.ProjectCrossProjectDateRulePreset
	ProjectCrossProjectDateRuleSlot    = configmodel.ProjectCrossProjectDateRuleSlot
	ProjectCrossSpaceField             = configmodel.ProjectCrossSpaceField
	ProjectCrossSpaceFieldDefinition   = configmodel.ProjectCrossSpaceFieldDefinition
	ProjectDefinition                  = configmodel.ProjectDefinition
	ProjectDefinitionDraft             = configmodel.ProjectDefinitionDraft
	ProjectDefinitionPublishChange     = configmodel.ProjectDefinitionPublishChange
	ProjectDefinitionPublishIssue      = configmodel.ProjectDefinitionPublishIssue
	ProjectDefinitionPublishPreview    = configmodel.ProjectDefinitionPublishPreview
	ProjectDefinitionPublishTypeImpact = configmodel.ProjectDefinitionPublishTypeImpact
	ProjectDefinitionRelease           = configmodel.ProjectDefinitionRelease
	ProjectDefinitionReleaseChange     = configmodel.ProjectDefinitionReleaseChange
	ProjectDefinitionReleaseComparison = configmodel.ProjectDefinitionReleaseComparison
	ProjectDefinitionReleasePage       = configmodel.ProjectDefinitionReleasePage
	ProjectDefinitionReleaseSummary    = configmodel.ProjectDefinitionReleaseSummary
	ProjectDefinitionSimulationInput   = configmodel.ProjectDefinitionSimulationInput
	ProjectDefinitionSimulationResult  = configmodel.ProjectDefinitionSimulationResult
	ProjectDefinitionTemplateUpgrade   = configmodel.ProjectDefinitionTemplateUpgrade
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
	ProjectTemplateCapturePreview      = configmodel.ProjectTemplateCapturePreview
	ProjectTemplateDraft               = configmodel.ProjectTemplateDraft
	ProjectTemplateDraftSummary        = configmodel.ProjectTemplateDraftSummary
	ProjectTemplateImportInput         = configmodel.ProjectTemplateImportInput
	ProjectTemplateImportItem          = configmodel.ProjectTemplateImportItem
	ProjectTemplateImportPreview       = configmodel.ProjectTemplateImportPreview
	ProjectTemplateImportReference     = configmodel.ProjectTemplateImportReference
	ProjectTemplateImportRename        = configmodel.ProjectTemplateImportRename
	ProjectTemplatePublicationPreview  = configmodel.ProjectTemplatePublicationPreview
	ProjectTemplateRelease             = configmodel.ProjectTemplateRelease
	ProjectTemplateSharedView          = configmodel.ProjectTemplateSharedView
	ProjectTemplateUpgradeChange       = configmodel.ProjectTemplateUpgradeChange
	ProjectTemplateUpgradeEntry        = configmodel.ProjectTemplateUpgradeEntry
	ProjectTemplateUpgradeInput        = configmodel.ProjectTemplateUpgradeInput
	ProjectTemplateUpgradeProject      = configmodel.ProjectTemplateUpgradeProject
	ProjectTemplateUpgradeResult       = configmodel.ProjectTemplateUpgradeResult
	ProjectTemplateUpgradeSelection    = configmodel.ProjectTemplateUpgradeSelection
	ProjectTreeViewSettings            = configmodel.ProjectTreeViewSettings
	ProjectWorkItemBaselinePolicy      = configmodel.ProjectWorkItemBaselinePolicy
	ProjectWorkItemType                = configmodel.ProjectWorkItemType
	ProjectWorkflow                    = configmodel.ProjectWorkflow
	ProjectWorkflowNode                = configmodel.ProjectWorkflowNode
	ProjectWorkflowTransition          = configmodel.ProjectWorkflowTransition
	ProjectWorkflowUpgradeCounts       = configmodel.ProjectWorkflowUpgradeCounts
	ProjectWorkflowUpgradeStatus       = configmodel.ProjectWorkflowUpgradeStatus
	PublishProjectDefinitionDraftInput = configmodel.PublishProjectDefinitionDraftInput
	PublishProjectTemplateDraftInput   = configmodel.PublishProjectTemplateDraftInput
	RecordFlowTransition               = configmodel.RecordFlowTransition
	RecordNode                         = configmodel.RecordNode
	RecordNodeAttempt                  = configmodel.RecordNodeAttempt
	RecordNodeConclusion               = configmodel.RecordNodeConclusion
	RecordNodeFlow                     = configmodel.RecordNodeFlow
	RecordNodeMigrationOrigin          = configmodel.RecordNodeMigrationOrigin
	RecordNodeRevision                 = configmodel.RecordNodeRevision
	RecordNodeVote                     = configmodel.RecordNodeVote
	RecordNumberSeries                 = configmodel.RecordNumberSeries
	RecordQueryFilter                  = configmodel.RecordQueryFilter
	RecordRelatedViewOperations        = configmodel.RecordRelatedViewOperations
	RecordTransitionForm               = configmodel.RecordTransitionForm
	RecordWorkflowMigrationOutcome     = configmodel.RecordWorkflowMigrationOutcome
	Relation                           = configmodel.Relation
	RestoreProjectDefinitionDraftInput = configmodel.RestoreProjectDefinitionDraftInput
	RoleAppearanceGroup                = configmodel.RoleAppearanceGroup
	RoleAppearancePolicy               = configmodel.RoleAppearancePolicy
	RoleDefaultRule                    = configmodel.RoleDefaultRule
	SaveProjectDefinitionDraftInput    = configmodel.SaveProjectDefinitionDraftInput
	SaveProjectTemplateDraftInput      = configmodel.SaveProjectTemplateDraftInput
	TaskTemplate                       = configmodel.TaskTemplate
	TaskTemplateCreateCondition        = configmodel.TaskTemplateCreateCondition
	TaskTemplateInitialLink            = configmodel.TaskTemplateInitialLink
	TaskTemplateItem                   = configmodel.TaskTemplateItem
	TaskTemplateNodeDependency         = configmodel.TaskTemplateNodeDependency
	TaskTemplateScheduleEndpoint       = configmodel.TaskTemplateScheduleEndpoint
	TaskTemplateScheduleRule           = configmodel.TaskTemplateScheduleRule
	Template                           = configmodel.Template
	TemplateConfigurationSummary       = configmodel.TemplateConfigurationSummary
	TemplatePublicationIssue           = configmodel.TemplatePublicationIssue
	TemplatePublicationLocation        = configmodel.TemplatePublicationLocation
	TemplateRecycleBinEntry            = configmodel.TemplateRecycleBinEntry
	TemplateRecycleBinPage             = configmodel.TemplateRecycleBinPage
	TemplateSimulationInput            = configmodel.TemplateSimulationInput
	TemplateSimulationResult           = configmodel.TemplateSimulationResult
	TemplateSimulationStep             = configmodel.TemplateSimulationStep
	TemplateSimulationStepResult       = configmodel.TemplateSimulationStepResult
	TemplateViewSnapshot               = configmodel.TemplateViewSnapshot
	TenantPermissionGroupSummary       = configmodel.TenantPermissionGroupSummary
	Type                               = configmodel.Type
	ViewInput                          = configmodel.ViewInput
	WorkItemActionPolicy               = configmodel.WorkItemActionPolicy
	WorkItemActionRule                 = configmodel.WorkItemActionRule
	WorkItemManagerAudience            = configmodel.WorkItemManagerAudience
	WorkItemOverallSchedule            = configmodel.WorkItemOverallSchedule
	WorkItemRelatedParticipant         = configmodel.WorkItemRelatedParticipant
	WorkItemTypeReuse                  = configmodel.WorkItemTypeReuse
	WorkItemVisibilityCondition        = configmodel.WorkItemVisibilityCondition
	WorkItemVisibilityRule             = configmodel.WorkItemVisibilityRule
	Workflow                           = configmodel.Workflow
	WorkflowSelectionRule              = configmodel.WorkflowSelectionRule
	WorkflowStatus                     = configmodel.WorkflowStatus
	WorkflowTransition                 = configmodel.WorkflowTransition
)

const (
	MaxProjectTemplateComponents      = configmodel.MaxProjectTemplateComponents
	MaxProjectTemplateUpgradeProjects = configmodel.MaxProjectTemplateUpgradeProjects
	NodeConclusionPassed              = configmodel.NodeConclusionPassed
	NodeConclusionNeutral             = configmodel.NodeConclusionNeutral
	NodeConclusionFailed              = configmodel.NodeConclusionFailed
)

type (
	RecordNumberSeriesWriter       = configmodel.RecordNumberSeriesWriter
	TemplateSampleSeeder           = configmodel.TemplateSampleSeeder
	ProjectRoleDefaultCollaborator = configmodel.ProjectRoleDefaultCollaborator
	WorkflowUpgradeBatchResult     = configmodel.WorkflowUpgradeBatchResult
	WorkflowUpgradeBatchExecutor   = configmodel.WorkflowUpgradeBatchExecutor
	TemplateBundle                 = configmodel.TemplateBundle
	ReuseComponentMapping          = configmodel.ReuseComponentMapping
	ConfigRuntime                  = configmodel.ConfigRuntime
)

func planningActor(actor Actor) planningkit.Actor {
	return planningkit.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}
}

func crossSpaceActor(actor Actor) crossspacekit.Actor {
	return crossspacekit.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		RequestID:      actor.RequestID,
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		TokenDigest:    actor.Bearer.TokenDigest(),
	}
}
