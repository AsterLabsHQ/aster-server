// Package definition serves the space governance and configuration HTTP contract.
package definition

import (
	"context"
	"encoding/json"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/identitycontract"
	domain "ones.local/backend/internal/domain/definition"
)

// Service is the space governance and configuration surface available to HTTP handlers.
type Service interface {
	ApplyTemplateUpgrade(ctx context.Context, actor domain.Actor, templateID string, input domain.ApplyProjectTemplateUpgradeInput) (domain.ProjectTemplateUpgradeResult, error)
	ApproveWorkItemTypeReuse(ctx context.Context, actor domain.Actor, projectID, id string) (domain.WorkItemTypeReuse, error)
	CompareProjectDefinitionReleases(ctx context.Context, actor domain.Actor, projectID string, fromRevision, toRevision int64) (domain.ProjectDefinitionReleaseComparison, error)
	Config(ctx context.Context, actor domain.Actor, projectID string) (domain.ProjectConfig, error)
	CreateProject(ctx context.Context, actor domain.Actor, input domain.CreateProjectInput) (domain.Project, error)
	CreateSpace(ctx context.Context, actor domain.Actor, name string) (domain.Space, error)
	CreateSpaceUserGroup(ctx context.Context, actor domain.Actor, spaceID string, input identitycontract.CreateTenantPermissionGroupInput) (identitycontract.TenantPermissionGroup, error)
	CreateTemplate(ctx context.Context, actor domain.Actor, input domain.CreateTemplateInput) (domain.Template, error)
	CreateWorkItemTypeReuse(ctx context.Context, actor domain.Actor, projectID string, input domain.CreateWorkItemTypeReuseInput) (domain.WorkItemTypeReuse, error)
	DecideSpaceAccessRequest(ctx context.Context, actor domain.Actor, spaceID, requestID string,
		input domain.DecideSpaceAccessRequestInput,
	) (domain.SpaceAccessRequest, error)
	DeleteProject(ctx context.Context, actor domain.Actor, projectID string, revision int64) (domain.ProjectRecycleBinEntry, error)
	DeleteSpace(ctx context.Context, actor domain.Actor, spaceID string, input domain.DeleteSpaceInput) (domain.SpaceRecycleBinEntry, error)
	DeleteTemplate(ctx context.Context, actor domain.Actor, templateID string, revision int64) (domain.TemplateRecycleBinEntry, error)
	DetachWorkItemTypeReuse(ctx context.Context, actor domain.Actor, projectID, id string) (domain.WorkItemTypeReuse, error)
	ImportProjectTemplate(ctx context.Context, actor domain.Actor, templateID string, input domain.ProjectTemplateImportInput, previewHash string) (domain.ProjectTemplateDraft, error)
	IncomingWorkItemTypeReuses(ctx context.Context, actor domain.Actor, spaceID string) ([]domain.WorkItemTypeReuse, error)
	MemberCandidates(ctx context.Context, actor domain.Actor, projectID string) ([]domain.Member, error)
	PreviewProjectCreation(ctx context.Context, actor domain.Actor, input domain.CreateProjectInput) (domain.ProjectCreationPreview, error)
	PreviewProjectDefinitionDraft(ctx context.Context, actor domain.Actor, projectID string, input domain.PreviewProjectDefinitionDraftInput) (domain.ProjectDefinitionPublishPreview, error)
	PreviewProjectPermissions(ctx context.Context, actor domain.Actor, projectID string, input domain.ProjectPermissionPreviewInput) (domain.ProjectPermissionPreview, error)
	PreviewProjectTemplateCapture(ctx context.Context, actor domain.Actor, projectID string) (domain.ProjectTemplateCapturePreview, error)
	PreviewProjectTemplateImport(ctx context.Context, actor domain.Actor, templateID string, input domain.ProjectTemplateImportInput) (domain.ProjectTemplateImportPreview, error)
	PreviewTemplateUpgrade(ctx context.Context, actor domain.Actor, templateID string, input domain.ProjectTemplateUpgradeInput) (domain.ProjectTemplateUpgradeResult, error)
	ProjectBusinessLines(ctx context.Context, actor domain.Actor, projectID string) (domain.BusinessLineDirectory, error)
	ProjectConfigurationAudit(ctx context.Context, actor domain.Actor, projectID string, query domain.ProjectConfigurationAuditQuery) (domain.ProjectConfigurationAuditPage, error)
	ProjectConfigurationAuditEvent(ctx context.Context, actor domain.Actor, projectID, eventID string) (domain.ProjectConfigurationAuditDetail, error)
	ProjectDefinitionDraft(ctx context.Context, actor domain.Actor, projectID string) (domain.ProjectDefinitionDraft, error)
	ProjectDefinitionRelease(ctx context.Context, actor domain.Actor, projectID string, revision int64) (domain.ProjectDefinitionRelease, error)
	ProjectDefinitionReleases(ctx context.Context, actor domain.Actor, projectID string, beforeRevision int64, limit int) (domain.ProjectDefinitionReleasePage, error)
	ProjectLifecycle(ctx context.Context, actor domain.Actor, projectID string) (domain.ProjectRecycleBinEntry, error)
	ProjectMembers(ctx context.Context, actor domain.Actor, projectID string) ([]domain.ProjectMember, error)
	ProjectPermissionGroups(ctx context.Context, actor domain.Actor, projectID string) ([]identitycontract.TenantPermissionGroupSummary, error)
	ProjectRecycleBin(ctx context.Context, actor domain.Actor, input domain.RecordPageQuery) (domain.ProjectRecycleBinPage, error)
	Projects(ctx context.Context, actor domain.Actor) ([]domain.Project, error)
	ProjectWorkflowUpgrade(ctx context.Context, actor domain.Actor, projectID string, revision int64, after string, limit int) (domain.ProjectWorkflowUpgradeStatus, error)
	PublishConfig(ctx context.Context, actor domain.Actor, projectID string, input domain.ProjectContentInput) (domain.ProjectConfig, error)
	PublishProjectDefinitionDraft(ctx context.Context, actor domain.Actor, projectID string, input domain.PublishProjectDefinitionDraftInput) (domain.ProjectConfig, error)
	PublishTemplateDraft(ctx context.Context, actor domain.Actor, templateID string, input domain.PublishProjectTemplateDraftInput) (domain.ProjectTemplateRelease, error)
	RemoveProjectMember(ctx context.Context, actor domain.Actor, projectID, memberID string) error
	RemoveSpaceMember(ctx context.Context, actor domain.Actor, spaceID, memberID string) error
	ReplaceSpaceAccessPolicy(ctx context.Context, actor domain.Actor, spaceID string, input domain.ReplaceSpaceAccessPolicyInput) (domain.SpaceAccessPolicy, error)
	ReplaceSpaceBusinessLineNodeGrants(ctx context.Context, actor domain.Actor, spaceID, lineID string, input domain.ReplaceBusinessLineNodeGrantsInput) (domain.BusinessLineNodeGrants, error)
	ReplaceSpaceBusinessLines(ctx context.Context, actor domain.Actor, spaceID string, input domain.ReplaceBusinessLineDirectoryInput) (domain.BusinessLineDirectory, error)
	ReplaceSpaceDepartmentGrants(ctx context.Context, actor domain.Actor, spaceID string, input domain.SpaceDepartmentGrantsInput) (domain.SpaceDepartmentGrants, error)
	RestoreProjectDefinitionDraft(ctx context.Context, actor domain.Actor, projectID string, sourceRevision int64, input domain.RestoreProjectDefinitionDraftInput) (domain.ProjectDefinitionDraft, error)
	RestoreProjectFromRecycleBin(ctx context.Context, actor domain.Actor, projectID string, revision int64) (domain.ProjectRecycleBinEntry, error)
	RestoreSpaceFromRecycleBin(ctx context.Context, actor domain.Actor, spaceID string, revision int64) (domain.SpaceRecycleBinEntry, error)
	RestoreTemplateFromRecycleBin(ctx context.Context, actor domain.Actor, templateID string, revision int64) (domain.TemplateRecycleBinEntry, error)
	SaveProjectDefinitionDraft(ctx context.Context, actor domain.Actor, projectID string, input domain.SaveProjectDefinitionDraftInput) (domain.ProjectDefinitionDraft, error)
	SaveTemplateDraft(ctx context.Context, actor domain.Actor, templateID string, input domain.SaveProjectTemplateDraftInput) (domain.ProjectTemplateDraft, error)
	SearchSpacePermissionGroupDepartments(ctx context.Context, actor domain.Actor, spaceID, name string) ([]domain.OrganizationDepartmentOption, error)
	SetProjectMember(ctx context.Context, actor domain.Actor, projectID, memberID, role string) (domain.ProjectMember, error)
	SetSpaceMember(ctx context.Context, actor domain.Actor, spaceID, memberID, role string) (domain.SpaceMember, error)
	SimulateProjectDefinitionDraft(ctx context.Context, actor domain.Actor, projectID string, input domain.ProjectDefinitionSimulationInput) (domain.ProjectDefinitionSimulationResult, error)
	SimulateTemplateDraft(ctx context.Context, actor domain.Actor, templateID string, input domain.TemplateSimulationInput) (domain.TemplateSimulationResult, error)
	SpaceAccessPolicy(ctx context.Context, actor domain.Actor, spaceID string) (domain.SpaceAccessPolicy, error)
	SpaceAccessRequestDetail(ctx context.Context, actor domain.Actor, spaceID, requestID string) (domain.SpaceAccessRequest, error)
	SpaceAccessRequests(ctx context.Context, actor domain.Actor, spaceID string,
		query domain.SpaceAccessRequestQuery,
	) (domain.SpaceAccessRequestPage, error)
	SpaceAudit(ctx context.Context, actor domain.Actor, spaceID string, query domain.SpaceAuditQuery) (domain.SpaceAuditPage, error)
	SpaceAuditEvent(ctx context.Context, actor domain.Actor, spaceID, eventID string) (domain.SpaceAuditDetail, error)
	SpaceBusinessLineNodeGrants(ctx context.Context, actor domain.Actor, spaceID, lineID string) (domain.BusinessLineNodeGrants, error)
	SpaceBusinessLines(ctx context.Context, actor domain.Actor, spaceID string) (domain.BusinessLineDirectory, error)
	SpaceDepartmentGrants(ctx context.Context, actor domain.Actor, spaceID string) (domain.SpaceDepartmentGrants, error)
	SpaceLifecycle(ctx context.Context, actor domain.Actor, spaceID string) (domain.SpaceRecycleBinEntry, error)
	SpaceMemberCandidates(ctx context.Context, actor domain.Actor, spaceID string) ([]domain.Member, error)
	SpaceMembers(ctx context.Context, actor domain.Actor, spaceID string) ([]domain.SpaceMember, error)
	SpacePermissionGroupHistoricalUsage(ctx context.Context, actor domain.Actor, spaceID, groupID string,
		query domain.PermissionGroupHistoricalUsageQuery,
	) (domain.PermissionGroupHistoricalUsagePage, error)
	SpacePermissionGroups(ctx context.Context, actor domain.Actor, spaceID string) ([]identitycontract.TenantPermissionGroupSummary, error)
	SpacePermissionGroupUsage(ctx context.Context, actor domain.Actor, spaceID, groupID string,
		query domain.PermissionGroupUsageQuery,
	) (domain.PermissionGroupUsagePage, error)
	SpaceRecycleBin(ctx context.Context, actor domain.Actor, input domain.RecordPageQuery) (domain.SpaceRecycleBinPage, error)
	Spaces(ctx context.Context, actor domain.Actor) ([]domain.Space, error)
	SpaceSettings(ctx context.Context, actor domain.Actor, spaceID string) (domain.SpaceSettings, error)
	SpaceUserGroup(ctx context.Context, actor domain.Actor, spaceID, groupID string) (identitycontract.TenantPermissionGroup, error)
	SpaceUserGroups(ctx context.Context, actor domain.Actor, spaceID string) (domain.SpaceUserGroupDirectory, error)
	SubmitSpaceAccessRequest(ctx context.Context, actor domain.Actor, spaceID, idempotencyKey string,
		input domain.SubmitSpaceAccessRequestInput,
	) (domain.SpaceAccessRequest, error)
	TemplateDraft(ctx context.Context, actor domain.Actor, templateID string) (domain.ProjectTemplateDraft, error)
	TemplateDrafts(ctx context.Context, actor domain.Actor) ([]domain.ProjectTemplateDraftSummary, error)
	TemplateRecycleBin(ctx context.Context, actor domain.Actor, input domain.RecordPageQuery) (domain.TemplateRecycleBinPage, error)
	TemplateRelease(ctx context.Context, actor domain.Actor, templateID string, revision int64) (domain.ProjectTemplateRelease, error)
	TemplateReleases(ctx context.Context, actor domain.Actor, templateID string) ([]domain.Template, error)
	Templates(ctx context.Context, actor domain.Actor) ([]domain.Template, error)
	TemplateUpgradeProjects(ctx context.Context, actor domain.Actor, templateID string) ([]domain.ProjectTemplateUpgradeProject, error)
	UpdateSpaceSettings(ctx context.Context, actor domain.Actor, spaceID string, input domain.UpdateSpaceSettingsInput) (domain.SpaceSettings, error)
	UpdateSpaceUserGroup(ctx context.Context, actor domain.Actor, spaceID, groupID string, input identitycontract.UpdateTenantPermissionGroupInput) (identitycontract.TenantPermissionGroup, error)
	ValidateTemplateDraftPublication(ctx context.Context, actor domain.Actor, templateID string, draftRevision int64) (domain.ProjectTemplatePublicationPreview, error)
	WorkItemTypeReuses(ctx context.Context, actor domain.Actor, projectID string) ([]domain.WorkItemTypeReuse, error)
}

// Hooks reuse the primary HTTP adapter's request validation and error format.
type Hooks struct {
	JSONBodyLimit                            int64
	ConfigJSONBodyLimit                      int64
	ReadJSON                                 func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ValidateObject                           func([]byte) error
	ValidateObjectMembers                    func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties                 func([]byte, ...string) error
	ValidateConfigurationJSON                func([]byte) error
	ReadConfigurationValue                   func(*json.Decoder, int) error
	ValidateDefinitionProperties             func([]byte) error
	ValidateCrossProjectDateRuleBindingArray func(json.RawMessage) error
	ValidateAutomationTemplates              func(json.RawMessage) error
	ValidateTemplateSavedViewJSON            func(json.RawMessage) error
	ValidateRoleAppearanceOverrides          func([]byte, bool) error
	NonnegativeJSONRevision                  func(json.RawMessage) bool
	ValidIdentifier                          func(string) bool
	ValidIdentifiers                         func([]string) bool
	ValidUniqueIdentifiers                   func([]string, int) bool
	ValidRecordPlanPreviewHash               func(string) bool
	ValidNodeConclusionComment               func(string) bool
	ReadIdempotencyKey                       func(kratoshttp.Context) (string, bool)
	ReadRecordPageValues                     func(kratoshttp.Context, url.Values, int) (domain.RecordPageQuery, bool)
	ReadRecycleBinPage                       func(kratoshttp.Context) (domain.RecordPageQuery, bool)
	ReadLifecycleDeleteRevision              func(kratoshttp.Context, string) (int64, bool)
	ReadRecycleBinRestoreRevision            func(kratoshttp.Context, string) (int64, bool)
	ReadPermissionGroupCreate                func(kratoshttp.Context) (identitycontract.CreateTenantPermissionGroupInput, bool)
	ReadPermissionGroupUpdate                func(kratoshttp.Context) (identitycontract.UpdateTenantPermissionGroupInput, bool)
	ValidPermissionGroupDepartmentIDs        func([]string) bool
	WriteError                               func(kratoshttp.Context, int, string, string) error
	HandleError                              func(kratoshttp.Context, string, error) error
}

type Handler struct {
	service Service
	hooks   Hooks
}

func NewHandler(service Service, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}
