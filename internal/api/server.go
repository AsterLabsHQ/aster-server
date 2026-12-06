package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	contract "ones.local/backend/api"
	planningapi "ones.local/backend/internal/api/planning"
	viewsapi "ones.local/backend/internal/api/views"
	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	queryviews "ones.local/backend/internal/query/views"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/webhook"
)

type Store interface {
	Ping(context.Context) error
	Me(context.Context, store.Principal) (store.Member, error)
	Applications(context.Context, store.Principal) ([]store.Application, error)
	CreateApplication(context.Context, store.Principal, store.CreateApplicationInput) (store.Application, error)
	ApplicationInstallations(context.Context, store.Principal) ([]store.ApplicationInstallation, error)
	InstallApplication(context.Context, store.Principal, store.InstallApplicationInput) (store.ApplicationInstallationCredential, error)
	RotateApplicationSecret(context.Context, store.Principal, string) (store.ApplicationInstallationCredential, error)
	UninstallApplication(context.Context, store.Principal, string) error
	ApplicationProjectGrants(context.Context, store.Principal, string) ([]store.ApplicationProjectGrant, error)
	SetApplicationProjectGrant(context.Context, store.Principal, string, string, string) (store.ApplicationProjectGrant, error)
	RemoveApplicationProjectGrant(context.Context, store.Principal, string, string) error
	ApplicationIdentity(context.Context, store.Principal) (store.ApplicationIdentity, error)
	IssueApplicationToken(context.Context, string, string, []string) (store.ApplicationAccessToken, error)
	ResolveApplicationToken(context.Context, string) (store.Principal, error)
	ResolveMemberAccessToken(context.Context, string) (store.Principal, error)
	MemberAccessTokens(context.Context, store.Principal, string) ([]store.MemberAccessToken, error)
	IssueMemberAccessToken(context.Context, store.Principal, string, store.IssueMemberAccessTokenInput) (store.IssuedMemberAccessToken, error)
	RevokeMemberAccessToken(context.Context, store.Principal, string, string) error
	PasswordLogin(context.Context, store.PasswordLoginInput) (store.MemberSessionCredential, error)
	ChangePassword(context.Context, store.Principal, string, string, string) error
	SetTenantMemberLogin(context.Context, store.Principal, string, string) (store.TenantMember, error)
	IssuePasswordSetup(context.Context, store.Principal, string) (store.PasswordSetup, error)
	PasswordSetupInvitation(context.Context, string) (store.PasswordSetupInvitation, error)
	CompletePasswordSetup(context.Context, string, string) (store.MemberSessionCredential, error)
	StartMemberLogin(context.Context, string, string) (store.MemberLoginAttempt, error)
	ConsumeMemberLogin(context.Context, string, string) (store.MemberLoginChallenge, error)
	CreateMemberSession(context.Context, string, string, string, store.MemberSessionProvider) (store.MemberSessionCredential, error)
	ResolveMemberSession(context.Context, string) (store.MemberSession, error)
	RevokeMemberSession(context.Context, string) error
	RevokeMemberProviderSession(context.Context, string, store.MemberSessionProvider, string) error
	TenantProfile(context.Context, store.Principal) (store.TenantProfile, error)
	TenantMembers(context.Context, store.Principal) ([]store.TenantMember, error)
	TenantMember(context.Context, store.Principal, string) (store.TenantMember, error)
	CreateTenantMember(context.Context, store.Principal, store.CreateTenantMemberInput) (store.TenantMember, error)
	UpdateTenantMemberProfile(context.Context, store.Principal, string, store.UpdateTenantMemberProfileInput) (store.TenantMember, error)
	SetTenantMemberActive(context.Context, store.Principal, string, bool) (store.TenantMember, error)
	OrganizationDirectory(context.Context, store.Principal) (store.OrganizationDirectory, error)
	ReplaceOrganizationDirectory(context.Context, store.Principal, store.OrganizationDirectoryInput) (store.OrganizationDirectory, error)
	TenantPermissionGroups(context.Context, store.Principal) ([]store.TenantPermissionGroupSummary, error)
	TenantPermissionGroup(context.Context, store.Principal, string) (store.TenantPermissionGroup, error)
	CreateTenantPermissionGroup(context.Context, store.Principal, store.CreateTenantPermissionGroupInput) (store.TenantPermissionGroup, error)
	UpdateTenantPermissionGroup(context.Context, store.Principal, string, store.UpdateTenantPermissionGroupInput) (store.TenantPermissionGroup, error)
	TenantWorkCalendar(context.Context, store.Principal) (store.TenantWorkCalendar, error)
	UpdateTenantWorkCalendar(context.Context, store.Principal, store.TenantWorkCalendar) (store.TenantWorkCalendar, error)
	PreviewTenantWorkCalendar(context.Context, store.Principal, store.WorkCalendarPreviewInput) (store.WorkCalendarPreview, error)
	PlanningTeams(context.Context, store.Principal, string) ([]store.PlanningTeamSummary, error)
	PlanningTeam(context.Context, store.Principal, string) (store.PlanningTeam, error)
	CreatePlanningTeam(context.Context, store.Principal, store.CreatePlanningTeamInput) (store.PlanningTeam, error)
	UpdatePlanningTeam(context.Context, store.Principal, string, store.UpdatePlanningTeamInput) (store.PlanningTeam, error)
	MemberNotifications(context.Context, store.Principal, store.MemberNotificationQuery) (store.MemberNotificationPage, error)
	MemberMetricDigest(context.Context, store.Principal, string) (store.NotificationContent, error)
	CountUnreadMemberNotifications(context.Context, store.Principal, string, string) (int64, error)
	MarkMemberNotificationRead(context.Context, store.Principal, string) (store.MemberNotification, error)
	MarkAllMemberNotificationsRead(context.Context, store.Principal, string) (int64, error)
	EventSubscriptions(context.Context, store.Principal, string) ([]store.EventSubscription, error)
	CreateEventSubscription(context.Context, store.Principal, store.CreateEventSubscriptionInput) (store.EventSubscription, error)
	DeleteEventSubscription(context.Context, store.Principal, string) error
	EventSubscriptionEvents(context.Context, store.Principal, string, store.EventFeedQuery) (store.EventFeedPage, error)
	EventSubscriptionCheckpoint(context.Context, store.Principal, string) (store.EventCheckpoint, error)
	PrepareWebhookVerification(context.Context, store.Principal, string) (store.WebhookVerification, error)
	ActivateVerifiedWebhook(context.Context, store.Principal, store.WebhookVerification) (store.EventSubscription, error)
	WebhookDeliveries(context.Context, store.Principal, string, store.WebhookDeliveryQuery) (store.WebhookDeliveryPage, error)
	ReplayWebhookDelivery(context.Context, store.Principal, string, string) (store.WebhookDelivery, error)
	MyWork(context.Context, store.Principal, store.MyWorkQuery) (store.MyWorkPage, error)
	MyWorkTime(context.Context, store.Principal, store.WorkTimeEntryListInput) (store.MyWorkTimeOverview, error)
	PanoramaViews(context.Context, store.Principal) ([]store.PanoramaView, error)
	PanoramaView(context.Context, store.Principal, string) (store.PanoramaView, error)
	PanoramaViewAccess(context.Context, store.Principal, string) (store.PanoramaViewAccessInput, error)
	UpdatePanoramaViewAccess(context.Context, store.Principal, string, store.PanoramaViewAccessInput) (store.PanoramaViewAccessInput, error)
	CreatePanoramaView(context.Context, store.Principal, store.PanoramaViewInput) (store.PanoramaView, error)
	UpdatePanoramaView(context.Context, store.Principal, string, store.PanoramaViewEditInput) (store.PanoramaView, error)
	DeletePanoramaView(context.Context, store.Principal, string, store.PanoramaSettingsRevision) error
	PanoramaViewRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.PanoramaViewRecycleBinPage, error)
	RestorePanoramaViewFromRecycleBin(context.Context, store.Principal, string, string, store.PanoramaRecycleRevision) (store.PanoramaView, error)
	UpdatePanoramaViewMembership(context.Context, store.Principal, string, store.PanoramaViewMembershipInput) (store.PanoramaView, error)
	QueryPanoramaView(context.Context, store.Principal, string, store.PanoramaViewQueryInput) (store.PanoramaViewPage, error)
	QueryPanoramaMetrics(context.Context, store.Principal, string, store.PanoramaMetricQueryInput) (store.PanoramaMetricResult, error)
	QueryPanoramaWorkloadTimeline(context.Context, store.Principal, string, store.PanoramaWorkloadTimelineInput) (store.PanoramaWorkloadTimelinePage, error)
	QuerySpaceWorkloadTimeline(context.Context, store.Principal, string, store.PanoramaWorkloadTimelineInput) (store.WorkloadTimelinePage, error)
	PanoramaWorkloadViewPins(context.Context, store.Principal, string) ([]store.PanoramaWorkloadViewPin, error)
	PinPanoramaWorkloadView(context.Context, store.Principal, string) (store.PanoramaWorkloadViewPin, error)
	UnpinPanoramaWorkloadView(context.Context, store.Principal, string) error
	PanoramaWorkloadNavigation(context.Context, store.Principal, string) (store.PanoramaWorkloadNavigation, error)
	SetPanoramaWorkloadNavigation(context.Context, store.Principal, string, store.PanoramaWorkloadNavigationPublication) (store.PanoramaWorkloadNavigationPublication, error)
	DrilldownPanoramaMetrics(context.Context, store.Principal, string, store.PanoramaMetricDrilldownInput) (store.PanoramaMetricDrilldownPage, error)
	PanoramaMetricCharts(context.Context, store.Principal, string) ([]store.MetricChart, error)
	PanoramaMetricChart(context.Context, store.Principal, string, string) (store.MetricChart, error)
	CreatePanoramaMetricChart(context.Context, store.Principal, string, store.MetricChartInput) (store.MetricChart, error)
	UpdatePanoramaMetricChart(context.Context, store.Principal, string, string, store.MetricChartInput) (store.MetricChart, error)
	DeletePanoramaMetricChart(context.Context, store.Principal, string, string, int64) error
	PanoramaMetricChartRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.MetricChartRecycleBinPage, error)
	RestorePanoramaMetricChartFromRecycleBin(context.Context, store.Principal, string, string, int64) (store.MetricChartRecycleBinEntry, error)
	QueryPanoramaMetricChart(context.Context, store.Principal, string, string) (store.PanoramaMetricResult, error)
	DrilldownPanoramaMetricChart(context.Context, store.Principal, string, string, store.PanoramaMetricDrilldownInput) (store.PanoramaMetricDrilldownPage, error)
	ProjectViewMetricCharts(context.Context, store.Principal, string, string) ([]store.MetricChart, error)
	ProjectViewMetricChart(context.Context, store.Principal, string, string, string) (store.MetricChart, error)
	CreateProjectViewMetricChart(context.Context, store.Principal, string, string, store.MetricChartInput) (store.MetricChart, error)
	UpdateProjectViewMetricChart(context.Context, store.Principal, string, string, string, store.MetricChartInput) (store.MetricChart, error)
	DeleteProjectViewMetricChart(context.Context, store.Principal, string, string, string, int64) error
	ProjectViewMetricChartRecycleBin(context.Context, store.Principal, string, string, store.RecordPageQuery) (store.MetricChartRecycleBinPage, error)
	RestoreProjectViewMetricChartFromRecycleBin(context.Context, store.Principal, string, string, string, int64) (store.MetricChartRecycleBinEntry, error)
	QueryProjectViewMetricChart(context.Context, store.Principal, string, string, string) (store.ProjectViewMetricResult, error)
	DrilldownProjectViewMetricChart(context.Context, store.Principal, string, string, string, store.ProjectViewMetricDrilldownInput) (store.ProjectViewMetricDrilldownPage, error)
	MetricBoards(context.Context, store.Principal, store.MetricBoardScope) ([]store.MetricBoard, error)
	MetricBoard(context.Context, store.Principal, string) (store.MetricBoard, error)
	CreateMetricBoard(context.Context, store.Principal, store.MetricBoardScope, store.MetricBoardInput) (store.MetricBoard, error)
	UpdateMetricBoard(context.Context, store.Principal, string, store.MetricBoardInput) (store.MetricBoard, error)
	DeleteMetricBoard(context.Context, store.Principal, string, int64) error
	MetricBoardRecycleBin(context.Context, store.Principal, store.MetricBoardScope, store.RecordPageQuery) (store.MetricBoardRecycleBinPage, error)
	RestoreMetricBoardFromRecycleBin(context.Context, store.Principal, string, int64) (store.MetricBoardRecycleBinEntry, error)
	MetricBoardAccess(context.Context, store.Principal, string) (store.ViewAccessInput, error)
	UpdateMetricBoardAccess(context.Context, store.Principal, string, store.ViewAccessInput) (store.ViewAccessInput, error)
	MetricBoardCharts(context.Context, store.Principal, string) ([]store.MetricBoardChart, error)
	MetricBoardChart(context.Context, store.Principal, string, string) (store.MetricBoardChart, error)
	CreateMetricBoardChart(context.Context, store.Principal, string, store.MetricBoardChartInput) (store.MetricBoardChart, error)
	UpdateMetricBoardChart(context.Context, store.Principal, string, string, store.MetricBoardChartInput) (store.MetricBoardChart, error)
	DeleteMetricBoardChart(context.Context, store.Principal, string, string, int64) error
	MetricBoardChartRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.MetricChartRecycleBinPage, error)
	RestoreMetricBoardChartFromRecycleBin(context.Context, store.Principal, string, string, int64) (store.MetricChartRecycleBinEntry, error)
	QueryMetricBoardChart(context.Context, store.Principal, string, string) (store.MetricBoardChartResult, error)
	DrilldownMetricBoardChart(context.Context, store.Principal, string, string, store.MetricBoardChartDrilldownInput) (store.MetricBoardChartDrilldownPage, error)
	RefreshMetricChartSnapshot(context.Context, store.Principal, store.MetricChartSnapshotRefreshInput) (store.MetricChartSnapshot, error)
	MetricChartSnapshotHistory(context.Context, store.Principal, store.MetricChartRef) ([]store.MetricChartSnapshot, error)
	MetricChartSnapshot(context.Context, store.Principal, string) (store.MetricChartSnapshot, error)
	ExportMetricChartCSV(context.Context, store.Principal, store.MetricChartRef) (store.RecordExportResult, error)
	Spaces(context.Context, store.Principal) ([]store.Space, error)
	SpaceLifecycle(context.Context, store.Principal, string) (store.SpaceRecycleBinEntry, error)
	SpaceRecycleBin(context.Context, store.Principal, store.RecordPageQuery) (store.SpaceRecycleBinPage, error)
	DeleteSpace(context.Context, store.Principal, string, store.DeleteSpaceInput) (store.SpaceRecycleBinEntry, error)
	RestoreSpaceFromRecycleBin(context.Context, store.Principal, string, int64) (store.SpaceRecycleBinEntry, error)
	CreateSpace(context.Context, store.Principal, string) (store.Space, error)
	SpaceSettings(context.Context, store.Principal, string) (store.SpaceSettings, error)
	UpdateSpaceSettings(context.Context, store.Principal, string, store.UpdateSpaceSettingsInput) (store.SpaceSettings, error)
	ListSpaceNotificationChannels(context.Context, store.Principal, string) ([]store.NotificationChannel, error)
	GetSpaceNotificationChannel(context.Context, store.Principal, string, string) (store.NotificationChannel, error)
	CreateSpaceNotificationChannel(context.Context, store.Principal, string, store.CreateNotificationChannelInput) (store.NotificationChannelResult, error)
	UpdateSpaceNotificationChannel(context.Context, store.Principal, string, string, store.UpdateNotificationChannelInput) (store.NotificationChannelResult, error)
	DeleteSpaceNotificationChannel(context.Context, store.Principal, string, string, int64) error
	ListProjectNotificationChannels(context.Context, store.Principal, string) ([]store.NotificationChannelChoice, error)
	SpaceMembers(context.Context, store.Principal, string) ([]store.SpaceMember, error)
	SpaceMemberCandidates(context.Context, store.Principal, string) ([]store.Member, error)
	SpacePermissionGroups(context.Context, store.Principal, string) ([]store.TenantPermissionGroupSummary, error)
	SpacePermissionGroupUsage(context.Context, store.Principal, string, string, store.PermissionGroupUsageQuery) (store.PermissionGroupUsagePage, error)
	SpacePermissionGroupHistoricalUsage(context.Context, store.Principal, string, string, store.PermissionGroupHistoricalUsageQuery) (store.PermissionGroupHistoricalUsagePage, error)
	SearchSpacePermissionGroupDepartments(context.Context, store.Principal, string, string) ([]store.OrganizationDepartmentOption, error)
	SpaceUserGroups(context.Context, store.Principal, string) (store.SpaceUserGroupDirectory, error)
	SpaceAccessPolicy(context.Context, store.Principal, string) (store.SpaceAccessPolicy, error)
	ReplaceSpaceAccessPolicy(context.Context, store.Principal, string, store.ReplaceSpaceAccessPolicyInput) (store.SpaceAccessPolicy, error)
	SpaceAccessRequests(context.Context, store.Principal, string, store.SpaceAccessRequestQuery) (store.SpaceAccessRequestPage, error)
	SpaceAccessRequestDetail(context.Context, store.Principal, string, string) (store.SpaceAccessRequest, error)
	SubmitSpaceAccessRequest(context.Context, store.Principal, string, string, store.SubmitSpaceAccessRequestInput) (store.SpaceAccessRequest, error)
	DecideSpaceAccessRequest(context.Context, store.Principal, string, string, store.DecideSpaceAccessRequestInput) (store.SpaceAccessRequest, error)
	SpaceDepartmentGrants(context.Context, store.Principal, string) (store.SpaceDepartmentGrants, error)
	ReplaceSpaceDepartmentGrants(context.Context, store.Principal, string, store.SpaceDepartmentGrantsInput) (store.SpaceDepartmentGrants, error)
	SpaceUserGroup(context.Context, store.Principal, string, string) (store.TenantPermissionGroup, error)
	CreateSpaceUserGroup(context.Context, store.Principal, string, store.CreateTenantPermissionGroupInput) (store.TenantPermissionGroup, error)
	UpdateSpaceUserGroup(context.Context, store.Principal, string, string, store.UpdateTenantPermissionGroupInput) (store.TenantPermissionGroup, error)
	SpaceBusinessLines(context.Context, store.Principal, string) (store.BusinessLineDirectory, error)
	ReplaceSpaceBusinessLines(context.Context, store.Principal, string, store.ReplaceBusinessLineDirectoryInput) (store.BusinessLineDirectory, error)
	SpaceBusinessLineNodeGrants(context.Context, store.Principal, string, string) (store.BusinessLineNodeGrants, error)
	ReplaceSpaceBusinessLineNodeGrants(context.Context, store.Principal, string, string, store.ReplaceBusinessLineNodeGrantsInput) (store.BusinessLineNodeGrants, error)
	SetSpaceMember(context.Context, store.Principal, string, string, string) (store.SpaceMember, error)
	RemoveSpaceMember(context.Context, store.Principal, string, string) error
	SpaceAudit(context.Context, store.Principal, string, store.SpaceAuditQuery) (store.SpaceAuditPage, error)
	SpaceAuditEvent(context.Context, store.Principal, string, string) (store.SpaceAuditDetail, error)
	CrossSpaceRelations(context.Context, store.Principal, string) ([]store.CrossSpaceRelation, error)
	CreateCrossSpaceRelation(context.Context, store.Principal, string, store.CreateCrossSpaceRelationInput) (store.CrossSpaceRelation, error)
	AcceptCrossSpaceRelation(context.Context, store.Principal, string, string, int64) (store.CrossSpaceRelation, error)
	RevokeCrossSpaceRelation(context.Context, store.Principal, string, string, int64) (store.CrossSpaceRelation, error)
	ListCrossSpaceSync(context.Context, store.Principal, string, string) ([]store.CrossSpaceSyncDirection, error)
	ListCrossSpaceSyncRuns(context.Context, store.Principal, string, string, string, store.RecordPageQuery) (store.CrossSpaceSyncRunPage, error)
	ListCrossSpaceFlows(context.Context, store.Principal, string, string) ([]store.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowGrant(context.Context, store.Principal, string, string, string, store.CrossSpaceFlowGrantInput) (store.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowRules(context.Context, store.Principal, string, string, string, store.CrossSpaceFlowRulesInput) (store.CrossSpaceFlowDirection, error)
	ListCrossSpaceNodeSync(context.Context, store.Principal, string, string) ([]store.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncGrant(context.Context, store.Principal, string, string, string, store.CrossSpaceNodeSyncGrantInput) (store.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncRules(context.Context, store.Principal, string, string, string, store.CrossSpaceNodeSyncRulesInput) (store.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceSyncGrant(context.Context, store.Principal, string, string, string, store.CrossSpaceSyncGrantInput) (store.CrossSpaceSyncDirection, error)
	SetCrossSpaceSyncRule(context.Context, store.Principal, string, string, string, store.CrossSpaceSyncRuleInput) (store.CrossSpaceSyncDirection, error)
	Projects(context.Context, store.Principal) ([]store.Project, error)
	CreateProject(context.Context, store.Principal, store.CreateProjectInput) (store.Project, error)
	ProjectLifecycle(context.Context, store.Principal, string) (store.ProjectRecycleBinEntry, error)
	ProjectRecycleBin(context.Context, store.Principal, store.RecordPageQuery) (store.ProjectRecycleBinPage, error)
	DeleteProject(context.Context, store.Principal, string, int64) (store.ProjectRecycleBinEntry, error)
	RestoreProjectFromRecycleBin(context.Context, store.Principal, string, int64) (store.ProjectRecycleBinEntry, error)
	PreviewProjectCreation(context.Context, store.Principal, store.CreateProjectInput) (store.ProjectCreationPreview, error)
	Config(context.Context, store.Principal, string) (store.ProjectConfig, error)
	PublishConfig(context.Context, store.Principal, string, store.ProjectContentInput) (store.ProjectConfig, error)
	ProjectConfigurationAudit(context.Context, store.Principal, string, store.ProjectConfigurationAuditQuery) (store.ProjectConfigurationAuditPage, error)
	ProjectConfigurationAuditEvent(context.Context, store.Principal, string, string) (store.ProjectConfigurationAuditDetail, error)
	ProjectDefinitionDraft(context.Context, store.Principal, string) (store.ProjectDefinitionDraft, error)
	SaveProjectDefinitionDraft(context.Context, store.Principal, string, store.SaveProjectDefinitionDraftInput) (store.ProjectDefinitionDraft, error)
	PreviewProjectDefinitionDraft(context.Context, store.Principal, string, store.PreviewProjectDefinitionDraftInput) (store.ProjectDefinitionPublishPreview, error)
	SimulateProjectDefinitionDraft(context.Context, store.Principal, string, store.ProjectDefinitionSimulationInput) (store.ProjectDefinitionSimulationResult, error)
	PublishProjectDefinitionDraft(context.Context, store.Principal, string, store.PublishProjectDefinitionDraftInput) (store.ProjectConfig, error)
	ProjectDefinitionReleases(context.Context, store.Principal, string, int64, int) (store.ProjectDefinitionReleasePage, error)
	ProjectDefinitionRelease(context.Context, store.Principal, string, int64) (store.ProjectDefinitionRelease, error)
	ProjectWorkflowUpgrade(context.Context, store.Principal, string, int64, string, int) (store.ProjectWorkflowUpgradeStatus, error)
	CompareProjectDefinitionReleases(context.Context, store.Principal, string, int64, int64) (store.ProjectDefinitionReleaseComparison, error)
	RestoreProjectDefinitionDraft(context.Context, store.Principal, string, int64, store.RestoreProjectDefinitionDraftInput) (store.ProjectDefinitionDraft, error)
	WorkItemTypeReuses(context.Context, store.Principal, string) ([]store.WorkItemTypeReuse, error)
	IncomingWorkItemTypeReuses(context.Context, store.Principal, string) ([]store.WorkItemTypeReuse, error)
	CreateWorkItemTypeReuse(context.Context, store.Principal, string, store.CreateWorkItemTypeReuseInput) (store.WorkItemTypeReuse, error)
	ApproveWorkItemTypeReuse(context.Context, store.Principal, string, string) (store.WorkItemTypeReuse, error)
	DetachWorkItemTypeReuse(context.Context, store.Principal, string, string) (store.WorkItemTypeReuse, error)
	ProjectBusinessLines(context.Context, store.Principal, string) (store.BusinessLineDirectory, error)
	ProjectRoleDefaultBindings(context.Context, store.Principal, string) (store.ProjectRoleDefaultBindings, error)
	ReplaceProjectRoleDefaultBindings(context.Context, store.Principal, string, store.ReplaceProjectRoleDefaultBindingsInput) (store.ProjectRoleDefaultBindings, error)
	ProjectCrossSpaceFieldBindings(context.Context, store.Principal, string) (store.ProjectCrossSpaceFieldBindings, error)
	ReplaceProjectCrossSpaceFieldBindings(context.Context, store.Principal, string, store.ReplaceProjectCrossSpaceFieldBindingsInput) (store.ProjectCrossSpaceFieldBindings, error)
	ProjectCrossProjectDateRuleBindings(context.Context, store.Principal, string) (store.ProjectCrossProjectDateRuleBindings, error)
	ReplaceProjectCrossProjectDateRuleBindings(context.Context, store.Principal, string, store.ReplaceProjectCrossProjectDateRuleBindingsInput) (store.ProjectCrossProjectDateRuleBindings, error)
	Templates(context.Context, store.Principal) ([]store.Template, error)
	PreviewProjectTemplateCapture(context.Context, store.Principal, string) (store.ProjectTemplateCapturePreview, error)
	CreateTemplate(context.Context, store.Principal, store.CreateTemplateInput) (store.Template, error)
	TemplateRecycleBin(context.Context, store.Principal, store.RecordPageQuery) (store.TemplateRecycleBinPage, error)
	DeleteTemplate(context.Context, store.Principal, string, int64) (store.TemplateRecycleBinEntry, error)
	RestoreTemplateFromRecycleBin(context.Context, store.Principal, string, int64) (store.TemplateRecycleBinEntry, error)
	TemplateDrafts(context.Context, store.Principal) ([]store.ProjectTemplateDraftSummary, error)
	TemplateDraft(context.Context, store.Principal, string) (store.ProjectTemplateDraft, error)
	SaveTemplateDraft(context.Context, store.Principal, string, store.SaveProjectTemplateDraftInput) (store.ProjectTemplateDraft, error)
	PreviewProjectTemplateImport(context.Context, store.Principal, string, store.ProjectTemplateImportInput) (store.ProjectTemplateImportPreview, error)
	ImportProjectTemplate(context.Context, store.Principal, string, store.ProjectTemplateImportInput, string) (store.ProjectTemplateDraft, error)
	ValidateTemplateDraftPublication(context.Context, store.Principal, string, int64) (store.ProjectTemplatePublicationPreview, error)
	SimulateTemplateDraft(context.Context, store.Principal, string, store.TemplateSimulationInput) (store.TemplateSimulationResult, error)
	PublishTemplateDraft(context.Context, store.Principal, string, store.PublishProjectTemplateDraftInput) (store.ProjectTemplateRelease, error)
	TemplateReleases(context.Context, store.Principal, string) ([]store.Template, error)
	TemplateRelease(context.Context, store.Principal, string, int64) (store.ProjectTemplateRelease, error)
	TemplateUpgradeProjects(context.Context, store.Principal, string) ([]store.ProjectTemplateUpgradeProject, error)
	PreviewTemplateUpgrade(context.Context, store.Principal, string, store.ProjectTemplateUpgradeInput) (store.ProjectTemplateUpgradeResult, error)
	ApplyTemplateUpgrade(context.Context, store.Principal, string, store.ApplyProjectTemplateUpgradeInput) (store.ProjectTemplateUpgradeResult, error)
	Workspace(context.Context, store.Principal, string) (store.Workspace, error)
	ProjectMembers(context.Context, store.Principal, string) ([]store.ProjectMember, error)
	PreviewProjectPermissions(context.Context, store.Principal, string, store.ProjectPermissionPreviewInput) (store.ProjectPermissionPreview, error)
	ProjectPermissionGroups(context.Context, store.Principal, string) ([]store.TenantPermissionGroupSummary, error)
	MemberCandidates(context.Context, store.Principal, string) ([]store.Member, error)
	SetProjectMember(context.Context, store.Principal, string, string, string) (store.ProjectMember, error)
	RemoveProjectMember(context.Context, store.Principal, string, string) error
	ProjectViewAccess(context.Context, store.Principal, string, string) (store.ViewAccessInput, error)
	UpdateProjectViewAccess(context.Context, store.Principal, string, string, store.ViewAccessInput) (store.ViewAccessInput, error)
	CreateView(context.Context, store.Principal, string, store.ViewInput) (store.SavedView, error)
	UpdateView(context.Context, store.Principal, string, string, store.ProjectViewEditInput) (store.SavedView, error)
	UpdateFixedViewMembership(context.Context, store.Principal, string, string, store.FixedViewMembershipInput) (store.SavedView, error)
	DeleteView(context.Context, store.Principal, string, string, store.ProjectViewLifecycleRevision) error
	ViewRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.ViewRecycleBinPage, error)
	RestoreViewFromRecycleBin(context.Context, store.Principal, string, string, store.ProjectViewLifecycleRevision) (store.ViewRecycleBinEntry, error)
	TaskTemplateCatalog(context.Context, store.Principal, string) (store.TaskTemplateCatalog, error)
	PreviewTaskTemplateSchedule(context.Context, store.Principal, string, string, string, store.TaskTemplateScheduleInput) (store.TaskTemplateSchedulePreview, error)
	ApplyTaskTemplate(context.Context, store.Principal, string, string, string, store.ApplyTaskTemplateInput) (store.ApplyTaskTemplateResult, error)
	CreateWorkItem(context.Context, store.Principal, string, store.CreateRecordInput, string) (store.Record, error)
	ProjectRecordSchema(context.Context, store.Principal, string) (store.ProjectRecordSchema, error)
	PanoramaWorkloadSourceOptions(context.Context, store.Principal, string) (store.PanoramaWorkloadSourceOptions, error)
	CreateRecordForm(context.Context, store.Principal, string, string) (store.RecordForm, error)
	Record(context.Context, store.Principal, string, string) (store.Record, error)
	UploadWorkItemAttachment(context.Context, store.Principal, string, string, []byte) (store.WorkItemAttachment, error)
	DownloadWorkItemAttachment(context.Context, store.Principal, string, string, string) (store.WorkItemAttachment, []byte, error)
	QueryRecords(context.Context, store.Principal, string, store.RecordQueryInput) (store.RecordQueryPage, error)
	QueryProjectViewSchedule(context.Context, store.Principal, string, string, store.RecordScheduleQuery) (store.RecordSchedulePage, error)
	QueryRecordsAcrossProjects(context.Context, store.Principal, store.CrossProjectRecordQueryInput) (store.CrossProjectRecordQueryPage, error)
	GlobalSearch(context.Context, store.Principal, store.GlobalSearchInput) (store.GlobalSearchResult, error)
	SuggestSearch(context.Context, store.Principal, string) (store.GlobalSearchResult, error)
	RecordRecentSearchItem(context.Context, store.Principal, store.RecentSearchItemRef) error
	RecentSearchItems(context.Context, store.Principal) ([]store.RecentSearchItem, error)
	PreviewRecordBatchUpdate(context.Context, store.Principal, string, store.RecordBatchUpdateInput) (store.RecordBatchUpdatePreview, error)
	ApplyRecordBatchUpdate(context.Context, store.Principal, string, store.RecordBatchUpdateInput) (store.WorkItemBatchResult, error)
	PreviewRecordBatchTransition(context.Context, store.Principal, string, store.RecordBatchTransitionInput) (store.RecordBatchUpdatePreview, error)
	ApplyRecordBatchTransition(context.Context, store.Principal, string, store.RecordBatchTransitionInput) (store.WorkItemBatchResult, error)
	PreviewRecordNodeIntentBatch(context.Context, store.Principal, string, store.RecordBatchNodeActionInput) (store.RecordBatchUpdatePreview, error)
	EnqueueRecordNodeIntentBatch(context.Context, store.Principal, string, store.RecordBatchNodeActionInput) (store.RecordNodeIntentReceipt, error)
	PreviewRecordBatchLifecycle(context.Context, store.Principal, string, store.RecordBatchLifecycleInput) (store.RecordBatchLifecyclePreview, error)
	ApplyRecordBatchLifecycle(context.Context, store.Principal, string, store.RecordBatchLifecycleInput) (store.RecordBatchLifecycleResult, error)
	ExportRecords(context.Context, store.Principal, string, store.RecordExportInput) (store.RecordExportResult, error)
	RecordImportTemplate(context.Context, store.Principal, string, string, string) (store.RecordImportTemplateResult, error)
	CreateRecordImport(context.Context, store.Principal, string, store.CreateRecordImportInput) (store.RecordImportSession, error)
	RecordImport(context.Context, store.Principal, string, string) (store.RecordImportSession, error)
	UpdateRecordImportMapping(context.Context, store.Principal, string, string, store.UpdateRecordImportMappingInput) (store.RecordImportSession, error)
	PreviewRecordImport(context.Context, store.Principal, string, string) (store.RecordImportPreviewResult, error)
	ApplyRecordImport(context.Context, store.Principal, string, string, store.ApplyRecordImportInput) (store.RecordImportSession, error)
	CancelRecordImport(context.Context, store.Principal, string, string) (store.RecordImportSession, error)
	RecordImportErrors(context.Context, store.Principal, string, string, string) (store.RecordImportTemplateResult, error)
	RecordDetailForm(context.Context, store.Principal, string, string) (store.RecordForm, error)
	RecordDetailMetricCharts(context.Context, store.Principal, string, string) ([]store.MetricChart, error)
	QueryRecordDetailMetricChart(context.Context, store.Principal, string, string, string) (store.RecordDetailMetricChartResult, error)
	DrilldownRecordDetailMetricChart(context.Context, store.Principal, string, string, string, store.RecordDetailMetricChartDrilldownInput) (store.RecordDetailMetricChartDrilldownPage, error)
	RecordRollups(context.Context, store.Principal, string, string) (store.RecordRollups, error)
	UpdateWorkItem(context.Context, store.Principal, string, string, store.UpdateWorkItemInput) (store.Record, error)
	RecordNodeSubmissionFlow(context.Context, store.Principal, string, string) (store.RecordNodeFlow, error)
	RecordPlan(context.Context, store.Principal, string, string) (store.RecordPlan, error)
	RecordPlanWithOptions(context.Context, store.Principal, string, string, store.RecordPlanOptions) (store.RecordPlan, error)
	RecordPlanActivityRevision(context.Context, store.Principal, string, string, string) (store.RecordPlanActivityRevisionResult, error)
	UpdateRecordPlan(context.Context, store.Principal, string, string, store.UpdateRecordPlanInput) (store.RecordPlanSettings, error)
	ListRecordPlanBaselines(context.Context, store.Principal, string, string) (store.RecordPlanBaselineList, error)
	RecordPlanBaseline(context.Context, store.Principal, string, string, string) (store.RecordPlanBaseline, error)
	CreateRecordPlanBaseline(context.Context, store.Principal, string, string, store.CreateRecordPlanBaselineInput) (store.RecordPlanBaselineSummary, error)
	UpdateRecordPlanBaseline(context.Context, store.Principal, string, string, string, store.UpdateRecordPlanBaselineInput) (store.RecordPlanBaselineSummary, error)
	DeleteRecordPlanBaseline(context.Context, store.Principal, string, string, string) error
	BatchCreateRecordPlanBaselines(context.Context, store.Principal, string, store.BatchCreateRecordPlanBaselinesInput) (store.BatchCreateRecordPlanBaselinesResult, error)
	CompareRecordPlanBaselines(context.Context, store.Principal, string, string, store.CompareRecordPlanBaselinesInput) (store.RecordPlanBaselineCompareResult, error)
	RecordPlanDraft(context.Context, store.Principal, string, string) (store.RecordPlanDraft, error)
	SaveRecordPlanDraft(context.Context, store.Principal, string, string, store.SaveRecordPlanDraftInput) (store.RecordPlanDraft, error)
	ResetRecordPlanDraft(context.Context, store.Principal, string, string, store.ResetRecordPlanDraftInput) (store.RecordPlanDraft, error)
	PreviewRecordPlanDraft(context.Context, store.Principal, string, string, store.PreviewRecordPlanDraftInput) (store.RecordPlanDraftPreview, error)
	PublishRecordPlanDraft(context.Context, store.Principal, string, string, store.PublishRecordPlanDraftInput) (store.RecordPlanDraftPublishResult, error)
	GetRecordNodePersonalPlan(context.Context, store.Principal, string, string, string) (store.RecordNodePersonalPlan, error)
	UpdateRecordNodePersonalPlan(context.Context, store.Principal, string, string, string, store.UpdateRecordNodePersonalPlanInput) (store.RecordNodePersonalPlan, error)
	ListRecordNodeTasks(context.Context, store.Principal, string, string, string) (store.RecordNodeTasks, error)
	GetRecordTaskNodeBinding(context.Context, store.Principal, string, string, string) (store.RecordTaskNodeBinding, error)
	SetRecordTaskNode(context.Context, store.Principal, string, string, string, store.SetRecordTaskNodeInput) (store.RecordTaskNodeBinding, error)
	UpdateRecordPlanDateRules(context.Context, store.Principal, string, string, store.UpdateRecordPlanDateRulesInput) (store.UpdateRecordPlanDateRulesResult, error)
	UpdateRecordPlanTaskDependencies(context.Context, store.Principal, string, string, string, store.UpdateRecordPlanTaskDependenciesInput) (store.RecordPlanTaskDependencyResult, error)
	UpdateRecordPlanActivityDependencies(context.Context, store.Principal, string, string, store.UpdateRecordPlanActivityDependenciesInput) (store.RecordPlanActivityDependencyResult, error)
	ListCrossProjectPlanDependencies(context.Context, store.Principal, string, string, store.CrossProjectPlanDependencyQuery) (store.CrossProjectPlanDependencyPage, error)
	UpdateCrossProjectPlanDependency(context.Context, store.Principal, string, string, store.UpdateCrossProjectPlanDependencyInput) (store.RecordPlanActivityDependencyResult, error)
	ListCrossProjectPlanDateRules(context.Context, store.Principal, string, string, store.CrossProjectPlanDateRuleQuery) (store.CrossProjectPlanDateRulePage, error)
	UpdateCrossProjectPlanDateRule(context.Context, store.Principal, string, string, store.UpdateCrossProjectPlanDateRuleInput) (store.RecordPlanActivityDependencyResult, error)
	ApplyRecordPlanCrossProjectDateRulePresets(context.Context, store.Principal, string, string, store.ApplyRecordPlanCrossProjectDateRulePresetsInput) (store.RecordPlanCrossProjectDateRulePresetsResult, error)
	ApplyRecordPlanPendingDateRules(context.Context, store.Principal, string, string, store.PendingDateRuleRevision) error
	DiscoverRecordPlanScheduleScope(context.Context, store.Principal, string, string) (store.RecordPlanScheduleScope, error)
	PreviewRecordPlanSchedule(context.Context, store.Principal, string, string, store.RecordPlanScheduleInput) (store.RecordPlanSchedulePreview, error)
	ApplyRecordPlanSchedule(context.Context, store.Principal, string, string, store.ApplyRecordPlanScheduleInput) (store.RecordPlanScheduleApplyResult, error)
	PreviewCrossProjectPlanSchedule(context.Context, store.Principal, store.CrossProjectPlanScheduleInput) (store.CrossProjectPlanSchedulePreview, error)
	ApplyCrossProjectPlanSchedule(context.Context, store.Principal, store.ApplyCrossProjectPlanScheduleInput) (store.CrossProjectPlanScheduleApplyResult, error)
	UndoCrossProjectPlanSchedule(context.Context, store.Principal, string) (store.CrossProjectPlanScheduleApplyResult, error)
	UndoRecordPlanSchedule(context.Context, store.Principal, string, string, string) (store.RecordPlanScheduleApplyResult, error)
	EnqueueRecordNodeIntent(context.Context, store.Principal, string, string, string, string, store.RecordNodeActionInput) (store.RecordNodeIntentReceipt, error)
	EnqueueRecordNodeNotificationIntent(context.Context, store.Principal, string, string, string, string, string, store.RecordNodeActionInput) (store.RecordNodeIntentReceipt, error)
	WithdrawRecordNodeIntent(context.Context, store.Principal, string, string) (store.RecordNodeIntentReceipt, error)
	TrimRecordReviewElement(context.Context, store.Principal, string, string, string, store.TrimRecordReviewElementInput) (store.RecordNodeFlow, error)
	AddRecordReviewElement(context.Context, store.Principal, string, string, string, store.AddRecordReviewElementInput) (store.RecordNodeFlow, error)
	RaiseRecordReviewIssue(context.Context, store.Principal, string, string, string, store.RaiseRecordReviewIssueInput) (store.RaisedRecordReviewIssue, error)
	RecordReviewIssues(context.Context, store.Principal, string, string, string, int, store.RecordPageQuery) (store.RecordReviewIssuePage, error)
	SetRecordNodeAssignees(context.Context, store.Principal, string, string, string, store.SetRecordNodeAssigneesInput) (store.RecordNodeFlow, error)
	PreviewRecordWorkflowMigration(context.Context, store.Principal, string, store.RecordWorkflowMigrationInput) (store.RecordWorkflowMigrationPreview, error)
	ApplyRecordWorkflowMigration(context.Context, store.Principal, string, store.RecordWorkflowMigrationInput, string) (store.RecordWorkflowMigrationResult, error)
	ArchivedRecords(context.Context, store.Principal, string, store.RecordPageQuery) (store.ArchivedRecordPage, error)
	DeleteRecord(context.Context, store.Principal, string, string, store.WorkItemRevision) error
	RecordRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.RecordRecycleBinPage, error)
	RestoreRecordFromRecycleBin(context.Context, store.Principal, string, string, store.WorkItemRevision) (store.RecordRecycleBinEntry, error)
	SetRecordArchived(context.Context, store.Principal, string, string, store.WorkItemRevision, bool) (store.Record, error)
	RecordHistory(context.Context, store.Principal, string, string, store.RecordPageQuery) (store.RecordHistoryPage, error)
	RecordComments(context.Context, store.Principal, string, string, store.RecordPageQuery) (store.RecordCommentPage, error)
	RecordFollowers(context.Context, store.Principal, string, string, store.RecordPageQuery) (store.RecordFollowerPage, error)
	SetRecordFollower(context.Context, store.Principal, string, string, string, bool) error
	FollowedRecords(context.Context, store.Principal, store.FollowedRecordQuery) (store.FollowedRecordPage, error)
	RecordComment(context.Context, store.Principal, string, string, string) (store.RecordComment, error)
	CreateRecordComment(context.Context, store.Principal, string, string, store.CreateRecordCommentInput, string) (store.RecordComment, error)
	UpdateRecordComment(context.Context, store.Principal, string, string, string, store.UpdateRecordCommentInput) (store.RecordComment, error)
	DeleteRecordComment(context.Context, store.Principal, string, string, string, int64) error
	ListWorkTimeEntries(context.Context, store.Principal, string, string, store.WorkTimeEntryListInput) (store.WorkTimeEntryPage, error)
	WorkTimeSummary(context.Context, store.Principal, string, string, store.WorkTimeSummaryInput) (store.WorkTimeSummary, error)
	CreateWorkTimeEntry(context.Context, store.Principal, string, string, store.CreateWorkTimeEntryInput, string) (store.WorkTimeEntry, error)
	UpdateWorkTimeEntry(context.Context, store.Principal, string, string, string, store.UpdateWorkTimeEntryInput) (store.WorkTimeEntry, error)
	VoidWorkTimeEntry(context.Context, store.Principal, string, string, string, int64) (store.WorkTimeEntry, error)
	ListRecordLinks(context.Context, store.Principal, string, string, store.RecordLinkQueryInput) (store.RecordLinkPage, error)
	ReadRecordRelatedView(context.Context, store.Principal, string, string, string, store.RecordPageQuery) (store.RecordRelatedViewPage, error)
	QueryRecordRelatedView(context.Context, store.Principal, string, string, string, store.RecordRelatedViewQuery) (store.RecordRelatedViewPage, error)
	GetRecordRelatedViewSettings(context.Context, store.Principal, string, string, string) (store.RecordRelatedViewSettings, error)
	PutRecordRelatedViewSettings(context.Context, store.Principal, string, string, string, store.RecordRelatedViewSettingsInput) (store.RecordRelatedViewSettings, error)
	BatchCreateRecordLinksFromView(context.Context, store.Principal, string, string, store.RecordLinkViewAttachGuard, []string) ([]store.Link, error)
	LocalRelatedViewCreateOptions(context.Context, store.Principal, string, string, string, string) (store.RecordLinkViewCreateOptions, error)
	BatchCreateCrossSpaceLinksFromView(context.Context, store.Principal, string, string, store.CrossSpaceRelatedViewGuard, []store.RelatedViewAttachTarget) ([]store.CrossSpaceRecordLink, error)
	PreviewLocalRelatedViewAttach(context.Context, store.Principal, string, string, store.RecordLinkViewAttachGuard, []string) (store.RelatedViewAttachPreview, error)
	ConfirmLocalRelatedViewAttach(context.Context, store.Principal, string, string, store.RecordLinkViewAttachGuard, []string, string) ([]store.Link, error)
	PreviewCrossSpaceRelatedViewAttach(context.Context, store.Principal, string, string, store.CrossSpaceRelatedViewGuard, []store.RelatedViewAttachTarget) (store.RelatedViewAttachPreview, error)
	ConfirmCrossSpaceRelatedViewAttach(context.Context, store.Principal, string, string, store.CrossSpaceRelatedViewGuard, []store.RelatedViewAttachTarget, string) ([]store.CrossSpaceRecordLink, error)
	CreateRecordLinkFromView(context.Context, store.Principal, string, string, store.CreateRecordLinkFromViewInput) (store.Link, error)
	ListRecordLinkCandidates(context.Context, store.Principal, string, string, store.RecordLinkCandidateQuery) (store.RecordLinkCandidatePage, error)
	ListCrossSpaceRecordLinks(context.Context, store.Principal, string, string, store.CrossSpaceLinkQueryInput) (store.CrossSpaceLinkPage, error)
	ListCrossSpaceRelatedViewCreateOptions(context.Context, store.Principal, string, string, store.CrossSpaceLinkQueryInput) (store.CrossSpaceRelatedViewCreateOptions, error)
	ListCrossSpaceLinkCandidates(context.Context, store.Principal, string, string, store.CrossSpaceCandidateQueryInput) (store.CrossSpaceCandidatePage, error)
	CrossSpaceFieldCandidates(context.Context, store.Principal, string, string, string, store.CrossSpaceFieldCandidateQueryInput) (store.CrossSpaceCandidatePage, error)
	CreateCrossSpaceRecordLink(context.Context, store.Principal, string, string, store.CreateCrossSpaceRecordLinkInput) (store.CrossSpaceRecordLink, error)
	DeleteCrossSpaceRecordLink(context.Context, store.Principal, string, string, string) error
	DeleteCrossSpaceFieldRecordLink(context.Context, store.Principal, string, string, string, store.CrossSpaceFieldLinkGuard) error
	CreateLink(context.Context, store.Principal, string, store.CreateLinkInput) (store.Link, error)
	DeleteLink(context.Context, store.Principal, string, store.Link) error
	ReplaceLink(context.Context, store.Principal, string, string, store.ReplaceLinkInput, string) (store.Link, error)
	ListProjectAutomationTemplates(context.Context, store.Principal, string) (store.ProjectAutomationTemplateCatalog, error)
	ListProjectAutomationExecutors(context.Context, store.Principal, string) ([]store.ProjectAutomationExecutor, error)
	ActivateProjectAutomationTemplate(context.Context, store.Principal, string, string, store.ActivateProjectAutomationTemplateInput) (store.AutomationRule, error)
	ListAutomationRules(context.Context, store.Principal, string) ([]store.AutomationRule, error)
	GetAutomationRule(context.Context, store.Principal, string, string) (store.AutomationRule, error)
	GetAutomationRuleRevision(context.Context, store.Principal, string, string, int64) (store.AutomationRule, error)
	PutAutomationRule(context.Context, store.Principal, string, string, store.AutomationRuleInput) (store.AutomationRule, error)
	DeleteAutomationRule(context.Context, store.Principal, string, string, int64) error
	PauseAutomationRule(context.Context, store.Principal, string, string, int64) (store.AutomationRule, error)
	PreviewAutomationRule(context.Context, store.Principal, string, string, store.AutomationPreviewInput) (store.AutomationPreview, error)
	ListAutomationRuns(context.Context, store.Principal, string, string, store.RecordPageQuery) (store.AutomationRunPage, error)
	PreviewAutomationCollection(context.Context, store.Principal, string, string, *int64) (store.AutomationCollectionPreview, error)
	ListAutomationCollectionBatches(context.Context, store.Principal, string, string, store.RecordPageQuery) (store.AutomationCollectionBatchPage, error)
}

// Config holds what the deployment decides about the HTTP surface. Every credential is resolved from storage.
type Config struct {
	// PlainHTTP drops the Secure attribute from cookies, for a loopback listener without TLS.
	PlainHTTP         bool
	WebhookSigningKey []byte
	// MemberOIDC is nil when people sign in with local logins only.
	MemberOIDC MemberOIDC
	// HolidayCalendars serves the regional holiday calendar routes owned by
	// the planning bounded context.
	HolidayCalendars planningapi.HolidayCalendarStore
	// Views serves the read-only project views listing, detail, and tree query
	// routes owned by internal/query/views.
	Views viewsapi.Reader
}

// NewViewsReader constructs the read-only views query service backed by db.
func NewViewsReader(db *sql.DB) viewsapi.Reader {
	return queryviews.NewService(platformdb.NewTxManager(db))
}

type service struct {
	storage          Store
	holidayCalendars planningapi.HolidayCalendarStore
	views            viewsapi.Reader
	secureCookies    bool
	memberOIDC       MemberOIDC
	webhookKey       []byte
	webhookClient    *webhook.Client
}

// Register attaches the HTTP contract to a Kratos server.
func Register(server *kratoshttp.Server, storage Store, cfg Config) error {
	if len(cfg.WebhookSigningKey) != 0 && len(cfg.WebhookSigningKey) != 32 {
		return errors.New("api webhook signing key must contain 32 bytes")
	}
	svc := service{
		storage:          storage,
		holidayCalendars: cfg.HolidayCalendars,
		views:            cfg.Views,
		secureCookies:    !cfg.PlainHTTP,
		memberOIDC:       cfg.MemberOIDC,
		webhookKey:       slices.Clone(cfg.WebhookSigningKey),
		webhookClient:    webhook.NewClient(),
	}

	root := server.Route("/", captureAccessLogRoute)
	for _, binding := range authorizationHTTPBindings(svc) {
		root.Handle(binding.entry.Method, binding.entry.Path, binding.handler)
	}
	return nil
}

func (s service) authorize(entry authz.HTTPEntry, handle authorizationHTTPHandler) kratoshttp.HandlerFunc {
	return s.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, _ authz.Subject) error {
		return handle(ctx, authenticated.actor, authenticated.sessionToken)
	})
}

func (s service) authorizeAuthenticated(
	entry authz.HTTPEntry,
	handle func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error,
) kratoshttp.HandlerFunc {
	return func(ctx kratoshttp.Context) error {
		requestID, err := ensureRequestID(ctx)
		if err != nil {
			return s.storeError(ctx, "", err)
		}
		ctx.Response().Header().Set("Cache-Control", "no-store")
		authenticated, err := s.authenticate(ctx, ctx.Request())
		var subject authz.Subject
		if err == nil {
			subject, err = authenticated.actor.AuthorizationSubject()
			if err != nil || !subject.MatchesCredential(authenticated.credential) {
				err = errUnauthenticated
			}
		}
		if errors.Is(err, errUnauthenticated) {
			ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
			return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid session or bearer credential is required")
		}
		if err != nil {
			return s.storeError(ctx, requestID, err)
		}
		authenticated.actor.RequestID = requestID
		captureAccessLogActor(ctx, authenticated.actor)
		allowed := entry.AllowsSubject(subject, authenticated.credential)
		if !allowed && authenticated.credential == authz.CredentialInstallationToken {
			return writeError(ctx, http.StatusForbidden, "application_operation_forbidden", "this operation requires a member identity")
		}
		if !isReadMethod(ctx.Request().Method) && authenticated.credential == authz.CredentialMemberSession &&
			!validSessionCSRF(ctx.Request(), authenticated.sessionToken) {
			return writeError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
		}
		for name, values := range ctx.Vars() {
			if len(values) != 1 || !validPathIdentifier(name, values[0]) {
				return writeError(ctx, http.StatusBadRequest, "invalid_path", "invalid resource identifier")
			}
		}
		captureAccessLogResources(ctx)
		if !allowed {
			return writeError(ctx, http.StatusForbidden, "session_required", "sign in with a browser session to manage credentials")
		}
		return handle(ctx, authenticated, subject)
	}
}

var errUnauthenticated = errors.New("invalid or missing authentication credential")

type authenticatedHTTPRequest struct {
	actor                   store.Principal
	credential              authz.CredentialSet
	sessionToken            string
	installationTokenDigest [32]byte
}

func (s service) authenticate(ctx context.Context, request *http.Request) (authenticatedHTTPRequest, error) {
	values := request.Header.Values("Authorization")
	if len(values) == 0 {
		cookies := request.CookiesNamed(s.sessionCookieName())
		if len(cookies) != 1 {
			return authenticatedHTTPRequest{}, errUnauthenticated
		}
		session, err := s.readMemberSession(ctx, cookies[0].Value)
		if err != nil {
			return authenticatedHTTPRequest{}, err
		}
		return authenticatedHTTPRequest{
			actor:        store.Principal{TenantID: session.TenantID, MemberID: session.MemberID},
			credential:   authz.CredentialMemberSession,
			sessionToken: cookies[0].Value,
		}, nil
	}
	if len(values) != 1 {
		return authenticatedHTTPRequest{}, errUnauthenticated
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return authenticatedHTTPRequest{}, errUnauthenticated
	}
	var authenticated authenticatedHTTPRequest
	var err error
	switch {
	case strings.HasPrefix(token, store.MemberAccessTokenPrefix):
		authenticated.credential = authz.CredentialMemberToken
		authenticated.actor, err = s.storage.ResolveMemberAccessToken(ctx, token)
	case strings.HasPrefix(token, store.ApplicationTokenPrefix):
		authenticated.credential = authz.CredentialInstallationToken
		authenticated.installationTokenDigest = sha256.Sum256([]byte(token))
		authenticated.actor, err = s.storage.ResolveApplicationToken(ctx, token)
	default:
		return authenticatedHTTPRequest{}, errUnauthenticated
	}
	var domain *store.Error
	if errors.As(err, &domain) && domain.Status == http.StatusUnauthorized {
		return authenticatedHTTPRequest{}, errUnauthenticated
	}
	return authenticated, err
}

func (s service) health(ctx kratoshttp.Context) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	if err := s.storage.Ping(ctx); err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, healthResult{Status: "unavailable"})
	}
	return ctx.JSON(http.StatusOK, healthResult{Status: "ok"})
}

func serveOpenAPI(ctx kratoshttp.Context) error {
	return ctx.Blob(http.StatusOK, "application/yaml; charset=utf-8", contract.OpenAPI())
}

func (s service) projects(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.Projects(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.Project{}
	}
	return ctx.JSON(http.StatusOK, projectList{Items: items})
}

func (s service) workspace(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.Workspace(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) createRecord(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateRecordInput](ctx, maxRecordValueJSONBody, validateCreateRecordJSON)
	if !ok {
		return nil
	}
	if !validIdentifier(input.TypeID) ||
		(input.OwnerID != "" && !store.ValidWorkItemID(input.OwnerID)) ||
		(input.WorkflowID != "" && !validIdentifier(input.WorkflowID)) ||
		!validIdentifiers(input.AssigneeIDs) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid record type, workflow, owner or member identifier")
	}
	if input.OwnerNodeID != "" && input.OwnerID == "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_task_owner_node", "an owner work item is required for a task's node")
	}
	if !validRoleAssignments(input.RoleAssignments) {
		return writeError(ctx, http.StatusBadRequest, "invalid_role_assignments", "use role identifiers and arrays of member identifiers")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	if input.ExpectedRoleDefaultsRevision != nil && *input.ExpectedRoleDefaultsRevision < 0 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a nonnegative role defaults revision")
	}
	if input.ExpectedCrossSpaceFieldBindingsRevision != nil && *input.ExpectedCrossSpaceFieldBindingsRevision < 0 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a nonnegative cross-space field bindings revision")
	}
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	projectID := ctx.Vars().Get("projectId")
	if guard := input.CrossSpaceRelatedView; guard != nil {
		if err := guard.ValidateForProject(projectID); err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		if key == "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply Idempotency-Key for a cross-space view creation")
		}
		if input.ExpectedConfigRevision == nil {
			return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the peer project's expected config revision")
		}
	}
	result, err := s.storage.CreateWorkItem(ctx, actor, projectID, input, key)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, store.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
}

func (s service) updateRecord(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.UpdateWorkItemInput](ctx, maxRecordValueJSONBody, validateUpdateRecordJSON)
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the scoped work item revision")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	if !validIdentifiers(input.AssigneeIDs) || (input.Status != nil && !validIdentifier(*input.Status)) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid status or member identifier")
	}
	if input.BusinessLineID != nil && *input.BusinessLineID != "" && !validIdentifier(*input.BusinessLineID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid business line identifier")
	}
	if !validRoleAssignments(input.RoleAssignments) {
		return writeError(ctx, http.StatusBadRequest, "invalid_role_assignments", "use role identifiers and arrays of member identifiers")
	}
	for fieldID := range input.TransitionValues {
		if !validIdentifier(fieldID) {
			return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid transition field identifier")
		}
	}
	vars := ctx.Vars()
	result, err := s.storage.UpdateWorkItem(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, store.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
}

func (s service) record(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.Record(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, store.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
}

func validRoleAssignments(assignments map[string][]string) bool {
	for roleID, members := range assignments {
		if !validIdentifier(roleID) || members == nil || !validIdentifiers(members) {
			return false
		}
	}
	return true
}

func (s service) createLink(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[store.CreateLinkInput](ctx)
	if !ok {
		return nil
	}
	if !validIdentifier(input.RelationID) || !store.ValidWorkItemID(input.SourceID) || !store.ValidWorkItemID(input.TargetID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid relation or record identifier")
	}
	result, err := s.storage.CreateLink(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (s service) deleteLink(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	input := store.Link{
		RelationID: vars.Get("relationId"),
		SourceID:   vars.Get("sourceId"),
		TargetID:   vars.Get("targetId"),
	}
	if err := s.storage.DeleteLink(ctx, actor, vars.Get("projectId"), input); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) storeError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := errs.MapHTTP(err)
	if mapped.WWWAuthenticate != "" {
		ctx.Response().Header().Set("WWW-Authenticate", mapped.WWWAuthenticate)
	}
	if mapped.Internal {
		logRequestFailure(ctx, "API request failed", requestID, err)
	}
	return writeErrorWithDetails(ctx, mapped.Status, mapped.Code, mapped.Message, mapped.Details)
}

type projectList struct {
	Items []store.Project `json:"items"`
}

type healthResult struct {
	Status string `json:"status"`
}

type errorResponse = errs.ResponseBody

func writeError(ctx kratoshttp.Context, status int, code, message string) error {
	return writeErrorWithDetails(ctx, status, code, message, nil)
}

func writeErrorWithDetails(ctx kratoshttp.Context, status int, code, message string, details any) error {
	captureAccessLogErrorCode(ctx, code)
	return ctx.JSON(status, errorResponse{
		Code: code, Message: message, RequestID: ctx.Response().Header().Get("X-Request-ID"), Details: details,
	})
}
