// Package definition serves the space governance HTTP contract.
package definition

import (
	"context"
	"encoding/json"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/identitycontract"
)

// Service is the space governance surface available to HTTP handlers.
type Service interface {
	CreateSpace(ctx context.Context, actor domain.Actor, name string) (domain.Space, error)
	CreateSpaceUserGroup(ctx context.Context, actor domain.Actor, spaceID string, input identitycontract.CreateTenantPermissionGroupInput) (identitycontract.TenantPermissionGroup, error)
	DecideSpaceAccessRequest(ctx context.Context, actor domain.Actor, spaceID, requestID string,
		input domain.DecideSpaceAccessRequestInput,
	) (domain.SpaceAccessRequest, error)
	DeleteProject(ctx context.Context, actor domain.Actor, projectID string, revision int64) (domain.ProjectRecycleBinEntry, error)
	DeleteSpace(ctx context.Context, actor domain.Actor, spaceID string, input domain.DeleteSpaceInput) (domain.SpaceRecycleBinEntry, error)
	MemberCandidates(ctx context.Context, actor domain.Actor, projectID string) ([]domain.Member, error)
	PreviewProjectPermissions(ctx context.Context, actor domain.Actor, projectID string, input domain.ProjectPermissionPreviewInput) (domain.ProjectPermissionPreview, error)
	ProjectBusinessLines(ctx context.Context, actor domain.Actor, projectID string) (domain.BusinessLineDirectory, error)
	ProjectConfigurationAudit(ctx context.Context, actor domain.Actor, projectID string, query domain.ProjectConfigurationAuditQuery) (domain.ProjectConfigurationAuditPage, error)
	ProjectConfigurationAuditEvent(ctx context.Context, actor domain.Actor, projectID, eventID string) (domain.ProjectConfigurationAuditDetail, error)
	ProjectLifecycle(ctx context.Context, actor domain.Actor, projectID string) (domain.ProjectRecycleBinEntry, error)
	ProjectMembers(ctx context.Context, actor domain.Actor, projectID string) ([]domain.ProjectMember, error)
	ProjectPermissionGroups(ctx context.Context, actor domain.Actor, projectID string) ([]identitycontract.TenantPermissionGroupSummary, error)
	ProjectRecycleBin(ctx context.Context, actor domain.Actor, input domain.RecordPageQuery) (domain.ProjectRecycleBinPage, error)
	Projects(ctx context.Context, actor domain.Actor) ([]domain.Project, error)
	RemoveProjectMember(ctx context.Context, actor domain.Actor, projectID, memberID string) error
	RemoveSpaceMember(ctx context.Context, actor domain.Actor, spaceID, memberID string) error
	ReplaceSpaceAccessPolicy(ctx context.Context, actor domain.Actor, spaceID string, input domain.ReplaceSpaceAccessPolicyInput) (domain.SpaceAccessPolicy, error)
	ReplaceSpaceBusinessLineNodeGrants(ctx context.Context, actor domain.Actor, spaceID, lineID string, input domain.ReplaceBusinessLineNodeGrantsInput) (domain.BusinessLineNodeGrants, error)
	ReplaceSpaceBusinessLines(ctx context.Context, actor domain.Actor, spaceID string, input domain.ReplaceBusinessLineDirectoryInput) (domain.BusinessLineDirectory, error)
	ReplaceSpaceDepartmentGrants(ctx context.Context, actor domain.Actor, spaceID string, input domain.SpaceDepartmentGrantsInput) (domain.SpaceDepartmentGrants, error)
	RestoreProjectFromRecycleBin(ctx context.Context, actor domain.Actor, projectID string, revision int64) (domain.ProjectRecycleBinEntry, error)
	RestoreSpaceFromRecycleBin(ctx context.Context, actor domain.Actor, spaceID string, revision int64) (domain.SpaceRecycleBinEntry, error)
	SearchSpacePermissionGroupDepartments(ctx context.Context, actor domain.Actor, spaceID, name string) ([]domain.OrganizationDepartmentOption, error)
	SetProjectMember(ctx context.Context, actor domain.Actor, projectID, memberID, role string) (domain.ProjectMember, error)
	SetSpaceMember(ctx context.Context, actor domain.Actor, spaceID, memberID, role string) (domain.SpaceMember, error)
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
	UpdateSpaceSettings(ctx context.Context, actor domain.Actor, spaceID string, input domain.UpdateSpaceSettingsInput) (domain.SpaceSettings, error)
	UpdateSpaceUserGroup(ctx context.Context, actor domain.Actor, spaceID, groupID string, input identitycontract.UpdateTenantPermissionGroupInput) (identitycontract.TenantPermissionGroup, error)
}

// Hooks reuse the primary HTTP adapter's request validation and error format.
type Hooks struct {
	JSONBodyLimit                     int64
	ReadJSON                          func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ValidateObject                    func([]byte) error
	ValidateObjectMembers             func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties          func([]byte, ...string) error
	NonnegativeJSONRevision           func(json.RawMessage) bool
	ValidIdentifier                   func(string) bool
	ValidIdentifiers                  func([]string) bool
	ReadIdempotencyKey                func(kratoshttp.Context) (string, bool)
	ReadRecordPageValues              func(kratoshttp.Context, url.Values, int) (domain.RecordPageQuery, bool)
	ReadRecycleBinPage                func(kratoshttp.Context) (domain.RecordPageQuery, bool)
	ReadLifecycleDeleteRevision       func(kratoshttp.Context, string) (int64, bool)
	ReadRecycleBinRestoreRevision     func(kratoshttp.Context, string) (int64, bool)
	ReadPermissionGroupCreate         func(kratoshttp.Context) (identitycontract.CreateTenantPermissionGroupInput, bool)
	ReadPermissionGroupUpdate         func(kratoshttp.Context) (identitycontract.UpdateTenantPermissionGroupInput, bool)
	ValidPermissionGroupDepartmentIDs func([]string) bool
	WriteError                        func(kratoshttp.Context, int, string, string) error
	HandleError                       func(kratoshttp.Context, string, error) error
}

type Handler struct {
	service Service
	hooks   Hooks
}

func NewHandler(service Service, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}
