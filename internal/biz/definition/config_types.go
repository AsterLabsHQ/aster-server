package definition

import "github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"

type (
	ApplyProjectTemplateUpgradeInput   = configmodel.ApplyProjectTemplateUpgradeInput
	CreateProjectInput                 = configmodel.CreateProjectInput
	CreateTemplateInput                = configmodel.CreateTemplateInput
	CreateWorkItemTypeReuseInput       = configmodel.CreateWorkItemTypeReuseInput
	PreviewProjectDefinitionDraftInput = configmodel.PreviewProjectDefinitionDraftInput
	ProjectConfig                      = configmodel.ProjectConfig
	ProjectContentInput                = configmodel.ProjectContentInput
	ProjectCreationPreview             = configmodel.ProjectCreationPreview
	ProjectDefinition                  = configmodel.ProjectDefinition
	ProjectDefinitionDraft             = configmodel.ProjectDefinitionDraft
	ProjectDefinitionPublishPreview    = configmodel.ProjectDefinitionPublishPreview
	ProjectDefinitionRelease           = configmodel.ProjectDefinitionRelease
	ProjectDefinitionReleaseComparison = configmodel.ProjectDefinitionReleaseComparison
	ProjectDefinitionReleasePage       = configmodel.ProjectDefinitionReleasePage
	ProjectDefinitionSimulationInput   = configmodel.ProjectDefinitionSimulationInput
	ProjectDefinitionSimulationResult  = configmodel.ProjectDefinitionSimulationResult
	ProjectTemplateCapturePreview      = configmodel.ProjectTemplateCapturePreview
	ProjectTemplateDraft               = configmodel.ProjectTemplateDraft
	ProjectTemplateDraftSummary        = configmodel.ProjectTemplateDraftSummary
	ProjectTemplateImportInput         = configmodel.ProjectTemplateImportInput
	ProjectTemplateImportPreview       = configmodel.ProjectTemplateImportPreview
	ProjectTemplatePublicationPreview  = configmodel.ProjectTemplatePublicationPreview
	ProjectTemplateRelease             = configmodel.ProjectTemplateRelease
	ProjectTemplateUpgradeInput        = configmodel.ProjectTemplateUpgradeInput
	ProjectTemplateUpgradeProject      = configmodel.ProjectTemplateUpgradeProject
	ProjectTemplateUpgradeResult       = configmodel.ProjectTemplateUpgradeResult
	ProjectWorkflowUpgradeStatus       = configmodel.ProjectWorkflowUpgradeStatus
	PublishProjectDefinitionDraftInput = configmodel.PublishProjectDefinitionDraftInput
	PublishProjectTemplateDraftInput   = configmodel.PublishProjectTemplateDraftInput
	RestoreProjectDefinitionDraftInput = configmodel.RestoreProjectDefinitionDraftInput
	SaveProjectDefinitionDraftInput    = configmodel.SaveProjectDefinitionDraftInput
	SaveProjectTemplateDraftInput      = configmodel.SaveProjectTemplateDraftInput
	Template                           = configmodel.Template
	TemplateRecycleBinEntry            = configmodel.TemplateRecycleBinEntry
	TemplateRecycleBinPage             = configmodel.TemplateRecycleBinPage
	TemplateSimulationInput            = configmodel.TemplateSimulationInput
	TemplateSimulationResult           = configmodel.TemplateSimulationResult
	WorkItemTypeReuse                  = configmodel.WorkItemTypeReuse
)

const (
	MaxProjectTemplateComponents      = configmodel.MaxProjectTemplateComponents
	MaxProjectTemplateUpgradeProjects = configmodel.MaxProjectTemplateUpgradeProjects
	NodeConclusionPassed              = configmodel.NodeConclusionPassed
	NodeConclusionNeutral             = configmodel.NodeConclusionNeutral
	NodeConclusionFailed              = configmodel.NodeConclusionFailed
)
