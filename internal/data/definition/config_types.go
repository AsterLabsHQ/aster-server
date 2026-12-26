package definition

import (
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	configmodeltx "github.com/AsterLabsHQ/aster-server/internal/data/tx/configmodel"
)

type (
	AutomationTemplate                 = configmodel.AutomationTemplate
	CompoundFieldChild                 = configmodel.CompoundFieldChild
	ConfigurationIssue                 = configmodel.ConfigurationIssue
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
	ProjectAggregateField              = configmodel.ProjectAggregateField
	ProjectAggregateFieldMapping       = configmodel.ProjectAggregateFieldMapping
	ProjectBusinessLineForm            = configmodel.ProjectBusinessLineForm
	ProjectCreationBusinessLineRouting = configmodel.ProjectCreationBusinessLineRouting
	ProjectCreationDependencies        = configmodel.ProjectCreationDependencies
	ProjectCreationGroupBinding        = configmodel.ProjectCreationGroupBinding
	ProjectCreationRoutingBinding      = configmodel.ProjectCreationRoutingBinding
	ProjectCrossProjectDateRuleBinding = configmodel.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRulePreset  = configmodel.ProjectCrossProjectDateRulePreset
	ProjectCrossProjectDateRuleSlot    = configmodel.ProjectCrossProjectDateRuleSlot
	ProjectCrossSpaceField             = configmodel.ProjectCrossSpaceField
	ProjectCrossSpaceFieldDefinition   = configmodel.ProjectCrossSpaceFieldDefinition
	ProjectDefinitionPublishChange     = configmodel.ProjectDefinitionPublishChange
	ProjectDefinitionPublishIssue      = configmodel.ProjectDefinitionPublishIssue
	ProjectDefinitionPublishTypeImpact = configmodel.ProjectDefinitionPublishTypeImpact
	ProjectDefinitionReleaseChange     = configmodel.ProjectDefinitionReleaseChange
	ProjectDefinitionReleaseSummary    = configmodel.ProjectDefinitionReleaseSummary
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
	ProjectTemplateImportItem          = configmodel.ProjectTemplateImportItem
	ProjectTemplateImportReference     = configmodel.ProjectTemplateImportReference
	ProjectTemplateImportRename        = configmodel.ProjectTemplateImportRename
	ProjectTemplateSharedView          = configmodel.ProjectTemplateSharedView
	ProjectTemplateUpgradeChange       = configmodel.ProjectTemplateUpgradeChange
	ProjectTemplateUpgradeEntry        = configmodel.ProjectTemplateUpgradeEntry
	ProjectTemplateUpgradeSelection    = configmodel.ProjectTemplateUpgradeSelection
	ProjectTreeViewSettings            = configmodel.ProjectTreeViewSettings
	ProjectWorkItemBaselinePolicy      = configmodel.ProjectWorkItemBaselinePolicy
	ProjectWorkItemType                = configmodel.ProjectWorkItemType
	ProjectWorkflow                    = configmodel.ProjectWorkflow
	ProjectWorkflowNode                = configmodel.ProjectWorkflowNode
	ProjectWorkflowTransition          = configmodel.ProjectWorkflowTransition
	ProjectWorkflowUpgradeCounts       = configmodel.ProjectWorkflowUpgradeCounts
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
	RoleAppearanceGroup                = configmodel.RoleAppearanceGroup
	RoleAppearancePolicy               = configmodel.RoleAppearancePolicy
	RoleDefaultRule                    = configmodel.RoleDefaultRule
	TaskTemplate                       = configmodel.TaskTemplate
	TaskTemplateCreateCondition        = configmodel.TaskTemplateCreateCondition
	TaskTemplateInitialLink            = configmodel.TaskTemplateInitialLink
	TaskTemplateItem                   = configmodel.TaskTemplateItem
	TaskTemplateNodeDependency         = configmodel.TaskTemplateNodeDependency
	TaskTemplateScheduleEndpoint       = configmodel.TaskTemplateScheduleEndpoint
	TaskTemplateScheduleRule           = configmodel.TaskTemplateScheduleRule
	TemplateConfigurationSummary       = configmodel.TemplateConfigurationSummary
	TemplatePublicationIssue           = configmodel.TemplatePublicationIssue
	TemplatePublicationLocation        = configmodel.TemplatePublicationLocation
	TemplateSimulationStep             = configmodel.TemplateSimulationStep
	TemplateSimulationStepResult       = configmodel.TemplateSimulationStepResult
	TemplateViewSnapshot               = configmodel.TemplateViewSnapshot
	TenantPermissionGroupSummary       = configmodel.TenantPermissionGroupSummary
	SprintSettings                     = configmodel.SprintSettings
	TerminationReason                  = configmodel.TerminationReason
	Type                               = configmodel.Type
	ViewInput                          = configmodel.ViewInput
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
	RecordNumberSeriesWriter           = configmodeltx.RecordNumberSeriesWriter
	RecordPresetCleaner                = configmodeltx.RecordPresetCleaner
	TemplateSampleSeeder               = configmodeltx.TemplateSampleSeeder
	ProjectRoleDefaultCollaborator     = configmodeltx.ProjectRoleDefaultCollaborator
	WorkflowUpgradeBatchResult         = configmodel.WorkflowUpgradeBatchResult
	WorkflowUpgradeBatchExecutor       = configmodeltx.WorkflowUpgradeBatchExecutor
	TemplateBundle                     = configmodel.TemplateBundle
	ReuseComponentMapping              = configmodel.ReuseComponentMapping
)

func planningActor(actor definitionbiz.Actor) planningmodel.Actor {
	return planningmodel.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}
}

func crossSpaceActor(actor definitionbiz.Actor) crossspacemodel.Actor {
	return crossspacemodel.Actor{
		TenantID:       actor.TenantID(),
		MemberID:       actor.MemberID(),
		RequestID:      actor.RequestID,
		AppID:          actor.ApplicationID(),
		InstallationID: actor.InstallationID(),
		TokenDigest:    actor.Bearer.TokenDigest(),
	}
}
