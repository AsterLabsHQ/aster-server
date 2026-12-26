package definition

import (
	"context"

	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
)

// Repo defines the definition operations.
type Repo interface {
	definitionquery.ProjectAccessReader
	SubmitProjectAccessRequest(ctx context.Context, actor Actor, projectID, idempotencyKey string, input SubmitProjectAccessRequestInput) (ProjectAccessRequest, error)
	DecideProjectAccessRequest(ctx context.Context, actor Actor, projectID, requestID string, input DecideProjectAccessRequestInput) (ProjectAccessRequest, error)
	WithdrawProjectAccessRequest(ctx context.Context, actor Actor, projectID, requestID string, input WithdrawProjectAccessRequestInput) (ProjectAccessRequest, error)
	ApplyTemplateUpgrade(ctx context.Context, actor Actor, templateID string, input ApplyProjectTemplateUpgradeInput) (ProjectTemplateUpgradeResult, error)
	ApproveWorkItemTypeReuse(ctx context.Context, actor Actor, projectID, id string) (WorkItemTypeReuse, error)
	CompareProjectDefinitionReleases(ctx context.Context, actor Actor, projectID string, fromRevision, toRevision int64) (ProjectDefinitionReleaseComparison, error)
	Config(ctx context.Context, actor Actor, projectID string) (ProjectConfig, error)
	CreateProject(ctx context.Context, actor Actor, input CreateProjectInput) (Project, error)
	CreateSpace(ctx context.Context, actor Actor, name string, idempotencyKey ...string) (Space, error)
	CreateSpaceUserGroup(ctx context.Context, actor Actor, spaceID string, input identitymodel.CreateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error)
	CreateTemplate(ctx context.Context, actor Actor, input CreateTemplateInput) (Template, error)
	CreateWorkItemTypeReuse(ctx context.Context, actor Actor, projectID string, input CreateWorkItemTypeReuseInput) (WorkItemTypeReuse, error)
	DecideSpaceAccessRequest(ctx context.Context, actor Actor, spaceID, requestID string,
		input DecideSpaceAccessRequestInput,
	) (SpaceAccessRequest, error)
	DeleteProject(ctx context.Context, actor Actor, projectID string, revision int64) (ProjectRecycleBinEntry, error)
	DeleteSpace(ctx context.Context, actor Actor, spaceID string, input DeleteSpaceInput) (SpaceRecycleBinEntry, error)
	DeleteTemplate(ctx context.Context, actor Actor, templateID string, revision int64) (TemplateRecycleBinEntry, error)
	DetachWorkItemTypeReuse(ctx context.Context, actor Actor, projectID, id string) (WorkItemTypeReuse, error)
	ImportProjectTemplate(ctx context.Context, actor Actor, templateID string, input ProjectTemplateImportInput, previewHash string) (ProjectTemplateDraft, error)
	IncomingWorkItemTypeReuses(ctx context.Context, actor Actor, spaceID string) ([]WorkItemTypeReuse, error)
	MemberCandidates(ctx context.Context, actor Actor, projectID string) ([]Member, error)
	PreviewProjectCreation(ctx context.Context, actor Actor, input CreateProjectInput) (ProjectCreationPreview, error)
	PreviewProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string, input PreviewProjectDefinitionDraftInput) (ProjectDefinitionPublishPreview, error)
	PreviewProjectPermissions(ctx context.Context, actor Actor, projectID string, input ProjectPermissionPreviewInput) (ProjectPermissionPreview, error)
	PreviewProjectTemplateCapture(ctx context.Context, actor Actor, projectID string) (ProjectTemplateCapturePreview, error)
	PreviewProjectTemplateImport(ctx context.Context, actor Actor, templateID string, input ProjectTemplateImportInput) (ProjectTemplateImportPreview, error)
	PreviewTemplateUpgrade(ctx context.Context, actor Actor, templateID string, input ProjectTemplateUpgradeInput) (ProjectTemplateUpgradeResult, error)
	ProjectBusinessLines(ctx context.Context, actor Actor, projectID string) (BusinessLineDirectory, error)
	ProjectConfigurationAudit(ctx context.Context, actor Actor, projectID string, query ProjectConfigurationAuditQuery) (ProjectConfigurationAuditPage, error)
	ProjectConfigurationAuditEvent(ctx context.Context, actor Actor, projectID, eventID string) (ProjectConfigurationAuditDetail, error)
	ProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string) (ProjectDefinitionDraft, error)
	ProjectDefinitionRelease(ctx context.Context, actor Actor, projectID string, revision int64) (ProjectDefinitionRelease, error)
	ProjectDefinitionReleases(ctx context.Context, actor Actor, projectID string, beforeRevision int64, limit int) (ProjectDefinitionReleasePage, error)
	ProjectLifecycle(ctx context.Context, actor Actor, projectID string) (ProjectRecycleBinEntry, error)
	ProjectMembers(ctx context.Context, actor Actor, projectID string) ([]ProjectMember, error)
	ProjectPermissionGroups(ctx context.Context, actor Actor, projectID string) ([]identitymodel.TenantPermissionGroupSummary, error)
	ProjectRecycleBin(ctx context.Context, actor Actor, input RecordPageQuery) (ProjectRecycleBinPage, error)
	Projects(ctx context.Context, actor Actor) ([]Project, error)
	ProjectSettings(ctx context.Context, actor Actor, projectID string) (ProjectSettings, error)
	ProjectWorkflowUpgrade(ctx context.Context, actor Actor, projectID string, revision int64, after string, limit int) (ProjectWorkflowUpgradeStatus, error)
	PublishConfig(ctx context.Context, actor Actor, projectID string, input ProjectContentInput) (ProjectConfig, error)
	PublishProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string, input PublishProjectDefinitionDraftInput) (ProjectConfig, error)
	PublishTemplateDraft(ctx context.Context, actor Actor, templateID string, input PublishProjectTemplateDraftInput) (ProjectTemplateRelease, error)
	RemoveProjectMember(ctx context.Context, actor Actor, projectID, memberID string) error
	RemoveSpaceMember(ctx context.Context, actor Actor, spaceID, memberID string) error
	ReplaceSpaceAccessPolicy(ctx context.Context, actor Actor, spaceID string, input ReplaceSpaceAccessPolicyInput) (SpaceAccessPolicy, error)
	ReplaceSpaceBusinessLineNodeGrants(ctx context.Context, actor Actor, spaceID, lineID string, input ReplaceBusinessLineNodeGrantsInput) (BusinessLineNodeGrants, error)
	ReplaceSpaceBusinessLines(ctx context.Context, actor Actor, spaceID string, input ReplaceBusinessLineDirectoryInput) (BusinessLineDirectory, error)
	ReplaceSpaceDepartmentGrants(ctx context.Context, actor Actor, spaceID string, input SpaceDepartmentGrantsInput) (SpaceDepartmentGrants, error)
	RestoreProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string, sourceRevision int64, input RestoreProjectDefinitionDraftInput) (ProjectDefinitionDraft, error)
	RestoreProjectFromRecycleBin(ctx context.Context, actor Actor, projectID string, revision int64) (ProjectRecycleBinEntry, error)
	RestoreSpaceFromRecycleBin(ctx context.Context, actor Actor, spaceID string, revision int64) (SpaceRecycleBinEntry, error)
	RestoreTemplateFromRecycleBin(ctx context.Context, actor Actor, templateID string, revision int64) (TemplateRecycleBinEntry, error)
	SaveProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string, input SaveProjectDefinitionDraftInput) (ProjectDefinitionDraft, error)
	SaveTemplateDraft(ctx context.Context, actor Actor, templateID string, input SaveProjectTemplateDraftInput) (ProjectTemplateDraft, error)
	SearchSpacePermissionGroupDepartments(ctx context.Context, actor Actor, spaceID string, query OrganizationDepartmentQuery) ([]OrganizationDepartmentOption, error)
	SetProjectMember(ctx context.Context, actor Actor, projectID, memberID, role string) (ProjectMember, error)
	SetSpaceMember(ctx context.Context, actor Actor, spaceID, memberID, role string) (SpaceMember, error)
	SimulateProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string, input ProjectDefinitionSimulationInput) (ProjectDefinitionSimulationResult, error)
	SimulateTemplateDraft(ctx context.Context, actor Actor, templateID string, input TemplateSimulationInput) (TemplateSimulationResult, error)
	SpaceAccessPolicy(ctx context.Context, actor Actor, spaceID string) (SpaceAccessPolicy, error)
	SpaceAccessAvailability(ctx context.Context, actor Actor, spaceID string) (SpaceAccessAvailability, error)
	SpaceAccessRequestDetail(ctx context.Context, actor Actor, spaceID, requestID string) (SpaceAccessRequest, error)
	SpaceAccessRequests(ctx context.Context, actor Actor, spaceID string,
		query SpaceAccessRequestQuery,
	) (SpaceAccessRequestPage, error)
	SpaceAudit(ctx context.Context, actor Actor, spaceID string, query SpaceAuditQuery) (SpaceAuditPage, error)
	SpaceAuditEvent(ctx context.Context, actor Actor, spaceID, eventID string) (SpaceAuditDetail, error)
	SpaceBusinessLineNodeGrants(ctx context.Context, actor Actor, spaceID, lineID string) (BusinessLineNodeGrants, error)
	SpaceBusinessLines(ctx context.Context, actor Actor, spaceID string) (BusinessLineDirectory, error)
	SpaceDepartmentGrants(ctx context.Context, actor Actor, spaceID string) (SpaceDepartmentGrants, error)
	SpaceLifecycle(ctx context.Context, actor Actor, spaceID string) (SpaceRecycleBinEntry, error)
	SpaceMemberCandidates(ctx context.Context, actor Actor, spaceID string) ([]Member, error)
	SpaceMembers(ctx context.Context, actor Actor, spaceID string) ([]SpaceMember, error)
	SpacePermissionGroupHistoricalUsage(ctx context.Context, actor Actor, spaceID, groupID string,
		query PermissionGroupHistoricalUsageQuery,
	) (PermissionGroupHistoricalUsagePage, error)
	SpacePermissionGroups(ctx context.Context, actor Actor, spaceID string) ([]identitymodel.TenantPermissionGroupSummary, error)
	SpacePermissionGroupUsage(ctx context.Context, actor Actor, spaceID, groupID string,
		query PermissionGroupUsageQuery,
	) (PermissionGroupUsagePage, error)
	SpaceRecycleBin(ctx context.Context, actor Actor, input RecordPageQuery) (SpaceRecycleBinPage, error)
	Spaces(ctx context.Context, actor Actor) ([]Space, error)
	SpaceSettings(ctx context.Context, actor Actor, spaceID string) (SpaceSettings, error)
	SpaceUserGroup(ctx context.Context, actor Actor, spaceID, groupID string) (identitymodel.TenantPermissionGroup, error)
	SpaceUserGroups(ctx context.Context, actor Actor, spaceID string) (SpaceUserGroupDirectory, error)
	SubmitSpaceAccessRequest(ctx context.Context, actor Actor, spaceID, idempotencyKey string,
		input SubmitSpaceAccessRequestInput,
	) (SpaceAccessRequest, error)
	TemplateDraft(ctx context.Context, actor Actor, templateID string) (ProjectTemplateDraft, error)
	TemplateDrafts(ctx context.Context, actor Actor) ([]ProjectTemplateDraftSummary, error)
	TemplateRecycleBin(ctx context.Context, actor Actor, input RecordPageQuery) (TemplateRecycleBinPage, error)
	TemplateRelease(ctx context.Context, actor Actor, templateID string, revision int64) (ProjectTemplateRelease, error)
	TemplateReleases(ctx context.Context, actor Actor, templateID string) ([]Template, error)
	Templates(ctx context.Context, actor Actor) ([]Template, error)
	TemplateUpgradeProjects(ctx context.Context, actor Actor, templateID string) ([]ProjectTemplateUpgradeProject, error)
	UpdateProjectSettings(ctx context.Context, actor Actor, projectID string, input UpdateProjectSettingsInput) (ProjectSettings, error)
	UpdateSpaceSettings(ctx context.Context, actor Actor, spaceID string, input UpdateSpaceSettingsInput) (SpaceSettings, error)
	UpdateSpaceUserGroup(ctx context.Context, actor Actor, spaceID, groupID string, input identitymodel.UpdateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error)
	ValidateTemplateDraftPublication(ctx context.Context, actor Actor, templateID string, draftRevision int64) (ProjectTemplatePublicationPreview, error)
	WorkItemTypeReuses(ctx context.Context, actor Actor, projectID string) ([]WorkItemTypeReuse, error)
}
