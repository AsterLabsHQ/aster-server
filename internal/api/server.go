package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	contract "ones.local/backend/api"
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
	ListHolidayCalendars(context.Context, store.Principal) ([]store.HolidayCalendarSummary, error)
	HolidayCalendar(context.Context, store.Principal, string, int) (store.HolidayCalendar, error)
	ReplaceHolidayCalendar(context.Context, store.Principal, string, int, store.ReplaceHolidayCalendarInput) (store.HolidayCalendar, error)
	DeleteHolidayCalendar(context.Context, store.Principal, string, int) error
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
	PanoramaViewAccess(context.Context, store.Principal, string) (store.ViewAccessInput, error)
	UpdatePanoramaViewAccess(context.Context, store.Principal, string, store.ViewAccessInput) (store.ViewAccessInput, error)
	CreatePanoramaView(context.Context, store.Principal, store.PanoramaViewInput) (store.PanoramaView, error)
	UpdatePanoramaView(context.Context, store.Principal, string, store.PanoramaViewInput) (store.PanoramaView, error)
	DeletePanoramaView(context.Context, store.Principal, string, int64) error
	PanoramaViewRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.ViewRecycleBinPage, error)
	RestorePanoramaViewFromRecycleBin(context.Context, store.Principal, string, string, int64) (store.ViewRecycleBinEntry, error)
	UpdatePanoramaViewMembership(context.Context, store.Principal, string, store.PanoramaViewMembershipInput) (store.PanoramaView, error)
	QueryPanoramaView(context.Context, store.Principal, string, store.PanoramaViewQueryInput) (store.PanoramaViewPage, error)
	QueryPanoramaMetrics(context.Context, store.Principal, string, store.PanoramaMetricQueryInput) (store.PanoramaMetricResult, error)
	QueryPanoramaWorkloadTimeline(context.Context, store.Principal, string, store.PanoramaWorkloadTimelineInput) (store.PanoramaWorkloadTimelinePage, error)
	QuerySpaceWorkloadTimeline(context.Context, store.Principal, string, store.PanoramaWorkloadTimelineInput) (store.PanoramaWorkloadTimelinePage, error)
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
	QueryProjectViewMetricChart(context.Context, store.Principal, string, string, string) (store.PanoramaMetricResult, error)
	DrilldownProjectViewMetricChart(context.Context, store.Principal, string, string, string, store.PanoramaMetricDrilldownInput) (store.PanoramaMetricDrilldownPage, error)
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
	Views(context.Context, store.Principal, string) ([]store.SavedView, error)
	View(context.Context, store.Principal, string, string) (store.SavedView, error)
	ProjectViewAccess(context.Context, store.Principal, string, string) (store.ViewAccessInput, error)
	UpdateProjectViewAccess(context.Context, store.Principal, string, string, store.ViewAccessInput) (store.ViewAccessInput, error)
	CreateView(context.Context, store.Principal, string, store.ViewInput) (store.SavedView, error)
	UpdateView(context.Context, store.Principal, string, string, store.ViewInput) (store.SavedView, error)
	UpdateFixedViewMembership(context.Context, store.Principal, string, string, store.FixedViewMembershipInput) (store.SavedView, error)
	DeleteView(context.Context, store.Principal, string, string, int64) error
	ViewRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.ViewRecycleBinPage, error)
	RestoreViewFromRecycleBin(context.Context, store.Principal, string, string, int64) (store.ViewRecycleBinEntry, error)
	TaskTemplateCatalog(context.Context, store.Principal, string) (store.TaskTemplateCatalog, error)
	PreviewTaskTemplateSchedule(context.Context, store.Principal, string, string, string, store.TaskTemplateScheduleInput) (store.TaskTemplateSchedulePreview, error)
	ApplyTaskTemplate(context.Context, store.Principal, string, string, string, store.ApplyTaskTemplateInput) (store.ApplyTaskTemplateResult, error)
	CreateRecord(context.Context, store.Principal, string, store.CreateRecordInput, string) (store.Record, error)
	ProjectRecordSchema(context.Context, store.Principal, string) (store.ProjectRecordSchema, error)
	PanoramaWorkloadSourceOptions(context.Context, store.Principal, string) (store.PanoramaWorkloadSourceOptions, error)
	CreateRecordForm(context.Context, store.Principal, string, string) (store.RecordForm, error)
	Record(context.Context, store.Principal, string, string) (store.Record, error)
	UploadWorkItemAttachment(context.Context, store.Principal, string, string, []byte) (store.WorkItemAttachment, error)
	DownloadWorkItemAttachment(context.Context, store.Principal, string, string, string) (store.WorkItemAttachment, []byte, error)
	QueryRecords(context.Context, store.Principal, string, store.RecordQueryInput) (store.RecordQueryPage, error)
	QueryRecordsAcrossProjects(context.Context, store.Principal, store.CrossProjectRecordQueryInput) (store.CrossProjectRecordQueryPage, error)
	GlobalSearch(context.Context, store.Principal, store.GlobalSearchInput) (store.GlobalSearchResult, error)
	SuggestSearch(context.Context, store.Principal, string) (store.GlobalSearchResult, error)
	RecordRecentSearchItem(context.Context, store.Principal, store.RecentSearchItemRef) error
	RecentSearchItems(context.Context, store.Principal) ([]store.RecentSearchItem, error)
	PreviewRecordBatchUpdate(context.Context, store.Principal, string, store.RecordBatchUpdateInput) (store.RecordBatchUpdatePreview, error)
	ApplyRecordBatchUpdate(context.Context, store.Principal, string, store.RecordBatchUpdateInput) (store.RecordBatchUpdateResult, error)
	PreviewRecordBatchTransition(context.Context, store.Principal, string, store.RecordBatchTransitionInput) (store.RecordBatchUpdatePreview, error)
	ApplyRecordBatchTransition(context.Context, store.Principal, string, store.RecordBatchTransitionInput) (store.RecordBatchUpdateResult, error)
	PreviewRecordBatchNodeAction(context.Context, store.Principal, string, store.RecordBatchNodeActionInput) (store.RecordBatchUpdatePreview, error)
	ApplyRecordBatchNodeAction(context.Context, store.Principal, string, store.RecordBatchNodeActionInput) (store.RecordBatchUpdateResult, error)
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
	UpdateRecord(context.Context, store.Principal, string, string, store.UpdateRecordInput) (store.Record, error)
	RecordNodeFlow(context.Context, store.Principal, string, string) (store.RecordNodeFlow, error)
	RecordPlan(context.Context, store.Principal, string, string) (store.RecordPlan, error)
	RecordPlanWithOptions(context.Context, store.Principal, string, string, store.RecordPlanOptions) (store.RecordPlan, error)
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
	SetRecordTaskNode(context.Context, store.Principal, string, string, string, store.SetRecordTaskNodeInput) (store.RecordTaskNodeBinding, error)
	UpdateRecordPlanDateRules(context.Context, store.Principal, string, string, store.UpdateRecordPlanDateRulesInput) (store.UpdateRecordPlanDateRulesResult, error)
	UpdateRecordPlanTaskDependencies(context.Context, store.Principal, string, string, string, store.UpdateRecordPlanTaskDependenciesInput) (store.RecordPlanTaskDependencyResult, error)
	UpdateRecordPlanActivityDependencies(context.Context, store.Principal, string, string, store.UpdateRecordPlanActivityDependenciesInput) (store.RecordPlanActivityDependencyResult, error)
	ListCrossProjectPlanDependencies(context.Context, store.Principal, string, string, store.CrossProjectPlanDependencyQuery) (store.CrossProjectPlanDependencyPage, error)
	UpdateCrossProjectPlanDependency(context.Context, store.Principal, string, string, store.UpdateCrossProjectPlanDependencyInput) (store.RecordPlanActivityDependencyResult, error)
	ListCrossProjectPlanDateRules(context.Context, store.Principal, string, string, store.CrossProjectPlanDateRuleQuery) (store.CrossProjectPlanDateRulePage, error)
	UpdateCrossProjectPlanDateRule(context.Context, store.Principal, string, string, store.UpdateCrossProjectPlanDateRuleInput) (store.RecordPlanActivityDependencyResult, error)
	ApplyRecordPlanCrossProjectDateRulePresets(context.Context, store.Principal, string, string, store.ApplyRecordPlanCrossProjectDateRulePresetsInput) (store.RecordPlanCrossProjectDateRulePresetsResult, error)
	DiscoverRecordPlanScheduleScope(context.Context, store.Principal, string, string) (store.RecordPlanScheduleScope, error)
	PreviewRecordPlanSchedule(context.Context, store.Principal, string, string, store.RecordPlanScheduleInput) (store.RecordPlanSchedulePreview, error)
	ApplyRecordPlanSchedule(context.Context, store.Principal, string, string, store.ApplyRecordPlanScheduleInput) (store.RecordPlanScheduleApplyResult, error)
	PreviewCrossProjectPlanSchedule(context.Context, store.Principal, store.CrossProjectPlanScheduleInput) (store.CrossProjectPlanSchedulePreview, error)
	ApplyCrossProjectPlanSchedule(context.Context, store.Principal, store.ApplyCrossProjectPlanScheduleInput) (store.CrossProjectPlanScheduleApplyResult, error)
	UndoCrossProjectPlanSchedule(context.Context, store.Principal, string) (store.CrossProjectPlanScheduleApplyResult, error)
	UndoRecordPlanSchedule(context.Context, store.Principal, string, string, string) (store.RecordPlanScheduleApplyResult, error)
	ActOnRecordNode(context.Context, store.Principal, string, string, string, store.RecordNodeActionInput) (store.RecordNodeFlow, error)
	TrimRecordReviewElement(context.Context, store.Principal, string, string, string, store.TrimRecordReviewElementInput) (store.RecordNodeFlow, error)
	AddRecordReviewElement(context.Context, store.Principal, string, string, string, store.AddRecordReviewElementInput) (store.RecordNodeFlow, error)
	RaiseRecordReviewIssue(context.Context, store.Principal, string, string, string, store.RaiseRecordReviewIssueInput) (store.RaisedRecordReviewIssue, error)
	RecordReviewIssues(context.Context, store.Principal, string, string, string, int, store.RecordPageQuery) (store.RecordReviewIssuePage, error)
	SetRecordNodeAssignees(context.Context, store.Principal, string, string, string, store.SetRecordNodeAssigneesInput) (store.RecordNodeFlow, error)
	PreviewRecordWorkflowMigration(context.Context, store.Principal, string, store.RecordWorkflowMigrationInput) (store.RecordWorkflowMigrationPreview, error)
	ApplyRecordWorkflowMigration(context.Context, store.Principal, string, store.RecordWorkflowMigrationInput, string) (store.RecordWorkflowMigrationResult, error)
	ArchivedRecords(context.Context, store.Principal, string, store.RecordPageQuery) (store.ArchivedRecordPage, error)
	DeleteRecord(context.Context, store.Principal, string, string, int64) error
	RecordRecycleBin(context.Context, store.Principal, string, store.RecordPageQuery) (store.RecordRecycleBinPage, error)
	RestoreRecordFromRecycleBin(context.Context, store.Principal, string, string, int64) (store.RecordRecycleBinEntry, error)
	SetRecordArchived(context.Context, store.Principal, string, string, int64, bool) (store.Record, error)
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
}

type service struct {
	storage       Store
	secureCookies bool
	memberOIDC    MemberOIDC
	webhookKey    []byte
	webhookClient *webhook.Client
}

// Register attaches the HTTP contract to a Kratos server.
func Register(server *kratoshttp.Server, storage Store, cfg Config) error {
	if len(cfg.WebhookSigningKey) != 0 && len(cfg.WebhookSigningKey) != 32 {
		return errors.New("api webhook signing key must contain 32 bytes")
	}
	svc := service{
		storage:       storage,
		secureCookies: !cfg.PlainHTTP,
		memberOIDC:    cfg.MemberOIDC,
		webhookKey:    slices.Clone(cfg.WebhookSigningKey),
		webhookClient: webhook.NewClient(),
	}

	root := server.Route("/", captureAccessLogRoute)
	root.GET("/healthz", svc.health)
	root.GET("/open/v1/openapi.yaml", serveOpenAPI)
	root.POST("/oauth/token", svc.applicationToken)
	root.GET("/open/v1/auth/oidc/start", svc.startMemberLogin)
	root.GET("/open/v1/auth/oidc/callback", svc.completeMemberLogin)
	root.POST("/open/v1/auth/oidc/backchannel-logout", svc.logoutMemberProviderSession)
	root.GET("/open/v1/auth/methods", svc.signInMethods)
	root.GET("/open/v1/auth/session", svc.memberSession)
	root.POST("/open/v1/auth/session", svc.passwordLogin)
	root.POST("/open/v1/auth/password-setup:inspect", svc.inspectPasswordSetup)
	root.POST("/open/v1/auth/password-setup:complete", svc.completePasswordSetup)
	root.PUT("/open/v1/me/password", svc.authorizedForSession(svc.changePassword))
	root.DELETE("/open/v1/auth/session", svc.logoutMemberSession)
	root.GET("/open/v1/tenant", svc.authorized(svc.tenantProfile))
	root.GET("/open/v1/tenant/members", svc.authorized(svc.tenantMembers))
	root.POST("/open/v1/tenant/members", svc.authorized(svc.createTenantMember))
	root.GET("/open/v1/tenant/members/{memberId}", svc.authorized(svc.tenantMember))
	root.PUT("/open/v1/tenant/members/{memberId}/profile", svc.authorized(svc.updateTenantMemberProfile))
	root.PUT("/open/v1/tenant/members/{memberId}/active", svc.authorized(svc.setTenantMemberActive))
	root.PUT("/open/v1/tenant/members/{memberId}/login", svc.authorized(svc.setTenantMemberLogin))
	root.POST("/open/v1/tenant/members/{memberId}/password-setup", svc.authorizedForSession(svc.issuePasswordSetup))
	root.GET("/open/v1/tenant/members/{memberId}/access-tokens", svc.authorized(svc.memberAccessTokens))
	root.POST("/open/v1/tenant/members/{memberId}/access-tokens", svc.authorizedForSession(svc.issueMemberAccessToken))
	root.DELETE("/open/v1/tenant/members/{memberId}/access-tokens/{tokenId}", svc.authorized(svc.revokeMemberAccessToken))
	root.GET("/open/v1/tenant/organization-directory", svc.authorized(svc.organizationDirectory))
	root.PUT("/open/v1/tenant/organization-directory", svc.authorized(svc.replaceOrganizationDirectory))
	root.GET("/open/v1/tenant/permission-groups", svc.authorized(svc.tenantPermissionGroups))
	root.POST("/open/v1/tenant/permission-groups", svc.authorized(svc.createTenantPermissionGroup))
	root.GET("/open/v1/tenant/permission-groups/{groupId}", svc.authorized(svc.tenantPermissionGroup))
	root.PUT("/open/v1/tenant/permission-groups/{groupId}", svc.authorized(svc.updateTenantPermissionGroup))
	root.GET("/open/v1/tenant/work-calendar", svc.authorized(svc.tenantWorkCalendar))
	root.PUT("/open/v1/tenant/work-calendar", svc.authorized(svc.updateTenantWorkCalendar))
	root.POST("/open/v1/tenant/work-calendar:preview", svc.authorized(svc.previewTenantWorkCalendar))
	root.GET("/open/v1/holiday-calendars", svc.authorized(svc.listHolidayCalendars))
	root.GET("/open/v1/holiday-calendars/{region}/{year}", svc.authorized(svc.holidayCalendar))
	root.PUT("/open/v1/holiday-calendars/{region}/{year}", svc.authorized(svc.replaceHolidayCalendar))
	root.DELETE("/open/v1/holiday-calendars/{region}/{year}", svc.authorized(svc.deleteHolidayCalendar))
	root.GET("/open/v1/planning-teams", svc.authorized(svc.planningTeams))
	root.POST("/open/v1/planning-teams", svc.authorized(svc.createPlanningTeam))
	root.GET("/open/v1/planning-teams/{teamId}", svc.authorized(svc.planningTeam))
	root.PUT("/open/v1/planning-teams/{teamId}", svc.authorized(svc.updatePlanningTeam))
	root.GET("/open/v1/me", svc.authorizedForMemberOrApplication(svc.me))
	root.GET("/open/v1/me/recent-items", svc.authorized(svc.recentSearchItems))
	root.POST("/open/v1/me/recent-items", svc.authorized(svc.recordRecentSearchItem))
	root.GET("/open/v1/me/notifications", svc.authorized(svc.memberNotifications))
	root.GET("/open/v1/me/notifications/unread-count", svc.authorized(svc.countUnreadMemberNotifications))
	root.GET("/open/v1/me/followed-work-items", svc.authorized(svc.followedRecords))
	root.POST("/open/v1/me/notifications/{notificationId}:read", svc.authorized(svc.markMemberNotificationRead))
	root.GET("/open/v1/me/notifications/{notificationId}/metric-digest", svc.authorized(svc.memberMetricDigest))
	root.POST("/open/v1/me/notifications:mark-all-read", svc.authorized(svc.markAllMemberNotificationsRead))
	root.GET("/open/v1/applications", svc.authorized(svc.applications))
	root.POST("/open/v1/applications", svc.authorized(svc.createApplication))
	root.GET("/open/v1/application-installations", svc.authorized(svc.applicationInstallations))
	root.POST("/open/v1/application-installations", svc.authorized(svc.installApplication))
	root.POST("/open/v1/application-installations/{installationId}:rotate-secret", svc.authorized(svc.rotateApplicationSecret))
	root.DELETE("/open/v1/application-installations/{installationId}", svc.authorized(svc.uninstallApplication))
	root.GET("/open/v1/application-installations/{installationId}/projects", svc.authorized(svc.applicationProjectGrants))
	root.PUT("/open/v1/application-installations/{installationId}/projects/{projectId}", svc.authorized(svc.setApplicationProjectGrant))
	root.DELETE("/open/v1/application-installations/{installationId}/projects/{projectId}", svc.authorized(svc.removeApplicationProjectGrant))
	root.GET("/open/v1/event-types", svc.authorizedForMemberOrApplication(svc.eventCatalog))
	root.GET("/open/v1/subscriptions", svc.authorizedForMemberOrApplication(svc.eventSubscriptions))
	root.POST("/open/v1/subscriptions", svc.authorizedForMemberOrApplication(svc.createEventSubscription))
	root.DELETE("/open/v1/subscriptions/{subscriptionId}", svc.authorizedForMemberOrApplication(svc.deleteEventSubscription))
	root.GET("/open/v1/subscriptions/{subscriptionId}/events", svc.authorizedForMemberOrApplication(svc.subscriptionEvents))
	root.GET("/open/v1/subscriptions/{subscriptionId}/checkpoint", svc.authorizedForMemberOrApplication(svc.subscriptionCheckpoint))
	root.POST("/open/v1/subscriptions/{subscriptionId}:verify", svc.authorizedForMemberOrApplication(svc.verifySubscription))
	root.GET("/open/v1/subscriptions/{subscriptionId}/deliveries", svc.authorizedForMemberOrApplication(svc.subscriptionDeliveries))
	root.POST("/open/v1/subscriptions/{subscriptionId}/deliveries/{deliveryId}:redeliver", svc.authorizedForMemberOrApplication(svc.replaySubscriptionDelivery))
	root.GET("/open/v1/my-work", svc.authorized(svc.myWork))
	root.GET("/open/v1/my-work/time-entries", svc.authorized(svc.myWorkTime))
	root.GET("/open/v1/panorama-views", svc.authorized(svc.panoramaViews))
	root.POST("/open/v1/panorama-views", svc.authorized(svc.createPanoramaView))
	root.GET("/open/v1/panorama-views/{viewId}", svc.authorized(svc.panoramaView))
	root.PUT("/open/v1/panorama-views/{viewId}", svc.authorized(svc.updatePanoramaView))
	root.GET("/open/v1/panorama-views/{viewId}/access", svc.authorized(svc.panoramaViewAccess))
	root.PUT("/open/v1/panorama-views/{viewId}/access", svc.authorized(svc.updatePanoramaViewAccess))
	root.DELETE("/open/v1/panorama-views/{viewId}", svc.authorized(svc.deletePanoramaView))
	root.PATCH("/open/v1/panorama-views/{viewId}/records", svc.authorized(svc.updatePanoramaViewMembership))
	root.POST("/open/v1/panorama-views/{viewId}/records:query", svc.authorized(svc.queryPanoramaView))
	root.POST("/open/v1/panorama-views/{viewId}/metrics:query", svc.authorized(svc.queryPanoramaMetrics))
	root.POST("/open/v1/panorama-views/{viewId}/workload-timeline:query", svc.authorized(svc.queryPanoramaWorkloadTimeline))
	root.PUT("/open/v1/panorama-views/{viewId}/workload-pin", svc.authorized(svc.pinPanoramaWorkloadView))
	root.DELETE("/open/v1/panorama-views/{viewId}/workload-pin", svc.authorized(svc.unpinPanoramaWorkloadView))
	root.PUT("/open/v1/panorama-views/{viewId}/workload-navigation", svc.authorized(svc.setPanoramaWorkloadNavigation))
	root.POST("/open/v1/panorama-views/{viewId}/metrics:drilldown", svc.authorized(svc.drilldownPanoramaMetrics))
	root.GET("/open/v1/panorama-views/{viewId}/charts", svc.authorizedForMemberOrApplication(svc.panoramaMetricCharts))
	root.POST("/open/v1/panorama-views/{viewId}/charts", svc.authorized(svc.createPanoramaMetricChart))
	root.GET("/open/v1/panorama-views/{viewId}/charts/recycle-bin", svc.authorized(svc.panoramaMetricChartRecycleBin))
	root.GET("/open/v1/panorama-views/{viewId}/charts/{chartId}", svc.authorizedForMemberOrApplication(svc.panoramaMetricChart))
	root.PUT("/open/v1/panorama-views/{viewId}/charts/{chartId}", svc.authorized(svc.updatePanoramaMetricChart))
	root.DELETE("/open/v1/panorama-views/{viewId}/charts/{chartId}", svc.authorized(svc.deletePanoramaMetricChart))
	root.POST("/open/v1/panorama-views/{viewId}/charts/{chartId}:restore", svc.authorized(svc.restorePanoramaMetricChartFromRecycleBin))
	root.POST("/open/v1/panorama-views/{viewId}/charts/{chartId}:query", svc.authorizedForMemberOrApplication(svc.queryPanoramaMetricChart))
	root.POST("/open/v1/panorama-views/{viewId}/charts/{chartId}:drilldown", svc.authorizedForMemberOrApplication(svc.drilldownPanoramaMetricChart))
	root.GET("/open/v1/spaces", svc.authorized(svc.spaces))
	root.POST("/open/v1/spaces", svc.authorized(svc.createSpace))
	root.GET("/open/v1/spaces/recycle-bin", svc.authorized(svc.spaceRecycleBin))
	root.GET("/open/v1/spaces/{spaceId}/lifecycle", svc.authorized(svc.spaceLifecycle))
	root.POST("/open/v1/spaces/{spaceId}:recycle", svc.authorized(svc.recycleSpace))
	root.POST("/open/v1/spaces/recycle-bin/{spaceId}:restore", svc.authorized(svc.restoreSpaceFromRecycleBin))
	root.GET("/open/v1/spaces/{spaceId}/settings", svc.authorized(svc.spaceSettings))
	root.GET("/open/v1/spaces/{spaceId}/workload-view-pins", svc.authorized(svc.panoramaWorkloadViewPins))
	root.GET("/open/v1/spaces/{spaceId}/workload-navigation", svc.authorized(svc.panoramaWorkloadNavigation))
	root.GET("/open/v1/spaces/{spaceId}/panorama-view-recycle-bin", svc.authorized(svc.panoramaViewRecycleBin))
	root.POST("/open/v1/spaces/{spaceId}/panorama-view-recycle-bin/{viewId}:restore", svc.authorized(svc.restorePanoramaViewFromRecycleBin))
	root.POST("/open/v1/spaces/{spaceId}/workload-timeline:query", svc.authorized(svc.querySpaceWorkloadTimeline))
	root.PUT("/open/v1/spaces/{spaceId}/settings", svc.authorized(svc.updateSpaceSettings))
	root.GET("/open/v1/spaces/{spaceId}/access-policy", svc.authorized(svc.spaceAccessPolicy))
	root.GET("/open/v1/spaces/{spaceId}/notification-channels", svc.authorized(svc.listSpaceNotificationChannels))
	root.POST("/open/v1/spaces/{spaceId}/notification-channels", svc.authorized(svc.createSpaceNotificationChannel))
	root.GET("/open/v1/spaces/{spaceId}/notification-channels/{channelId}", svc.authorized(svc.getSpaceNotificationChannel))
	root.PATCH("/open/v1/spaces/{spaceId}/notification-channels/{channelId}", svc.authorized(svc.updateSpaceNotificationChannel))
	root.DELETE("/open/v1/spaces/{spaceId}/notification-channels/{channelId}", svc.authorized(svc.deleteSpaceNotificationChannel))
	root.PUT("/open/v1/spaces/{spaceId}/access-policy", svc.authorized(svc.replaceSpaceAccessPolicy))
	root.GET("/open/v1/spaces/{spaceId}/access-requests", svc.authorized(svc.spaceAccessRequests))
	root.POST("/open/v1/spaces/{spaceId}/access-requests", svc.authorized(svc.submitSpaceAccessRequest))
	root.GET("/open/v1/spaces/{spaceId}/access-requests/{requestId}", svc.authorized(svc.spaceAccessRequestDetail))
	root.POST("/open/v1/spaces/{spaceId}/access-requests/{requestId}:decide", svc.authorized(svc.decideSpaceAccessRequest))
	root.GET("/open/v1/spaces/{spaceId}/members", svc.authorized(svc.spaceMembers))
	root.GET("/open/v1/spaces/{spaceId}/member-candidates", svc.authorized(svc.spaceMemberCandidates))
	root.GET("/open/v1/spaces/{spaceId}/permission-groups", svc.authorized(svc.spacePermissionGroups))
	root.GET("/open/v1/spaces/{spaceId}/permission-groups/{groupId}/usage", svc.authorized(svc.spacePermissionGroupUsage))
	root.GET("/open/v1/spaces/{spaceId}/permission-groups/{groupId}/historical-usage", svc.authorized(svc.spacePermissionGroupHistoricalUsage))
	root.GET("/open/v1/spaces/{spaceId}/user-group-departments", svc.authorized(svc.searchSpacePermissionGroupDepartments))
	root.GET("/open/v1/spaces/{spaceId}/system-user-group-departments", svc.authorized(svc.spaceDepartmentGrants))
	root.PUT("/open/v1/spaces/{spaceId}/system-user-group-departments", svc.authorized(svc.replaceSpaceDepartmentGrants))
	root.GET("/open/v1/spaces/{spaceId}/user-groups", svc.authorized(svc.spaceUserGroups))
	root.POST("/open/v1/spaces/{spaceId}/user-groups", svc.authorized(svc.createSpaceUserGroup))
	root.GET("/open/v1/spaces/{spaceId}/user-groups/{groupId}", svc.authorized(svc.spaceUserGroup))
	root.PUT("/open/v1/spaces/{spaceId}/user-groups/{groupId}", svc.authorized(svc.updateSpaceUserGroup))
	root.GET("/open/v1/spaces/{spaceId}/business-lines", svc.authorized(svc.spaceBusinessLines))
	root.PUT("/open/v1/spaces/{spaceId}/business-lines", svc.authorized(svc.replaceSpaceBusinessLines))
	root.GET("/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants", svc.authorized(svc.spaceBusinessLineNodeGrants))
	root.PUT("/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants", svc.authorized(svc.replaceSpaceBusinessLineNodeGrants))
	root.PUT("/open/v1/spaces/{spaceId}/members/{memberId}", svc.authorized(svc.setSpaceMember))
	root.DELETE("/open/v1/spaces/{spaceId}/members/{memberId}", svc.authorized(svc.removeSpaceMember))
	root.GET("/open/v1/spaces/{spaceId}/audit", svc.authorized(svc.spaceAudit))
	root.GET("/open/v1/spaces/{spaceId}/audit/{eventId}", svc.authorized(svc.spaceAuditEvent))
	root.GET("/open/v1/spaces/{spaceId}/cross-space-relations", svc.authorized(svc.crossSpaceRelations))
	root.POST("/open/v1/spaces/{spaceId}/cross-space-relations", svc.authorized(svc.createCrossSpaceRelation))
	root.POST("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:accept", svc.authorized(svc.acceptCrossSpaceRelation))
	root.POST("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:revoke", svc.authorized(svc.revokeCrossSpaceRelation))
	root.GET("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync", svc.authorized(svc.listCrossSpaceSync))
	root.GET("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/runs", svc.authorized(svc.listCrossSpaceSyncRuns))
	root.GET("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/flows", svc.authorized(svc.listCrossSpaceFlows))
	root.PUT("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-grant", svc.authorized(svc.setCrossSpaceFlowGrant))
	root.PUT("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-rules", svc.authorized(svc.setCrossSpaceFlowRules))
	root.GET("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/nodes", svc.authorized(svc.listCrossSpaceNodeSync))
	root.PUT("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-grant", svc.authorized(svc.setCrossSpaceNodeSyncGrant))
	root.PUT("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-rules", svc.authorized(svc.setCrossSpaceNodeSyncRules))
	root.PUT("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/grant", svc.authorized(svc.setCrossSpaceSyncGrant))
	root.PUT("/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/rule", svc.authorized(svc.setCrossSpaceSyncRule))
	root.GET("/open/v1/projects", svc.authorizedForMemberOrApplication(svc.projects))
	root.POST("/open/v1/projects", svc.authorized(svc.createProject))
	root.GET("/open/v1/projects/recycle-bin", svc.authorized(svc.projectRecycleBin))
	root.GET("/open/v1/projects/{projectId}/lifecycle", svc.authorized(svc.projectLifecycle))
	root.DELETE("/open/v1/projects/{projectId}", svc.authorized(svc.deleteProject))
	root.POST("/open/v1/projects/recycle-bin/{projectId}:restore", svc.authorized(svc.restoreProjectFromRecycleBin))
	root.POST("/open/v1/projects:preview", svc.authorized(svc.previewProjectCreation))
	root.GET("/open/v1/projects/{projectId}/configuration", svc.authorized(svc.projectConfig))
	root.GET("/open/v1/projects/{projectId}/business-lines", svc.authorizedForMemberOrApplication(svc.projectBusinessLines))
	root.PUT("/open/v1/projects/{projectId}/configuration", svc.authorized(svc.publishConfig))
	root.GET("/open/v1/projects/{projectId}/configuration-audit", svc.authorized(svc.projectConfigurationAudit))
	root.GET("/open/v1/projects/{projectId}/configuration-audit/{eventId}", svc.authorized(svc.projectConfigurationAuditEvent))
	root.GET("/open/v1/projects/{projectId}/definition-draft", svc.authorized(svc.projectDefinitionDraft))
	root.PUT("/open/v1/projects/{projectId}/definition-draft", svc.authorized(svc.saveProjectDefinitionDraft))
	root.POST("/open/v1/projects/{projectId}/definition-draft:preview", svc.authorized(svc.previewProjectDefinitionDraft))
	root.POST("/open/v1/projects/{projectId}/definition-draft:simulate", svc.authorized(svc.simulateProjectDefinitionDraft))
	root.POST("/open/v1/projects/{projectId}/definition-draft:publish", svc.authorized(svc.publishProjectDefinitionDraft))
	root.GET("/open/v1/projects/{projectId}/definition-releases", svc.authorized(svc.projectDefinitionReleases))
	root.GET("/open/v1/projects/{projectId}/definition-releases/{definitionRevision}", svc.authorized(svc.projectDefinitionRelease))
	root.GET("/open/v1/projects/{projectId}/definition-releases/{definitionRevision}/workflow-upgrade", svc.authorized(svc.projectWorkflowUpgrade))
	root.POST("/open/v1/projects/{projectId}/definition-releases:compare", svc.authorized(svc.compareProjectDefinitionReleases))
	root.POST("/open/v1/projects/{projectId}/definition-releases/{definitionRevision}:restore-draft", svc.authorized(svc.restoreProjectDefinitionDraft))
	root.GET("/open/v1/projects/{projectId}/work-item-type-reuses", svc.authorized(svc.workItemTypeReuses))
	root.POST("/open/v1/projects/{projectId}/work-item-type-reuses", svc.authorized(svc.createWorkItemTypeReuse))
	root.POST("/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:approve", svc.authorized(svc.approveWorkItemTypeReuse))
	root.POST("/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:detach", svc.authorized(svc.detachWorkItemTypeReuse))
	root.GET("/open/v1/spaces/{spaceId}/incoming-work-item-type-reuses", svc.authorized(svc.incomingWorkItemTypeReuses))
	root.GET("/open/v1/projects/{projectId}/role-default-bindings", svc.authorized(svc.projectRoleDefaultBindings))
	root.PUT("/open/v1/projects/{projectId}/role-default-bindings", svc.authorized(svc.replaceProjectRoleDefaultBindings))
	root.GET("/open/v1/projects/{projectId}/cross-space-field-bindings", svc.authorized(svc.projectCrossSpaceFieldBindings))
	root.PUT("/open/v1/projects/{projectId}/cross-space-field-bindings", svc.authorized(svc.replaceProjectCrossSpaceFieldBindings))
	root.GET("/open/v1/projects/{projectId}/cross-project-date-rule-bindings", svc.authorized(svc.projectCrossProjectDateRuleBindings))
	root.PUT("/open/v1/projects/{projectId}/cross-project-date-rule-bindings", svc.authorized(svc.replaceProjectCrossProjectDateRuleBindings))
	root.GET("/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates", svc.authorizedForMemberOrApplication(svc.crossSpaceFieldCandidates))
	root.POST("/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates", svc.authorizedForMemberOrApplication(svc.previewCrossSpaceFieldCandidates))
	root.GET("/open/v1/projects/{projectId}/template-capture-preview", svc.authorized(svc.previewProjectTemplateCapture))
	root.GET("/open/v1/templates", svc.authorized(svc.templates))
	root.POST("/open/v1/templates", svc.authorized(svc.createTemplate))
	root.GET("/open/v1/templates/recycle-bin", svc.authorized(svc.templateRecycleBin))
	root.DELETE("/open/v1/templates/{templateId}", svc.authorized(svc.deleteTemplate))
	root.POST("/open/v1/templates/recycle-bin/{templateId}:restore", svc.authorized(svc.restoreTemplateFromRecycleBin))
	root.GET("/open/v1/templates/drafts", svc.authorized(svc.templateDrafts))
	root.GET("/open/v1/templates/{templateId}/draft", svc.authorized(svc.templateDraft))
	root.PUT("/open/v1/templates/{templateId}/draft", svc.authorized(svc.saveTemplateDraft))
	root.POST("/open/v1/templates/{templateId}/draft:preview-template-import", svc.authorized(svc.previewProjectTemplateImport))
	root.POST("/open/v1/templates/{templateId}/draft:import-template", svc.authorized(svc.importProjectTemplate))
	root.POST("/open/v1/templates/{templateId}/draft:validate", svc.authorized(svc.validateTemplateDraftPublication))
	root.POST("/open/v1/templates/{templateId}/draft:simulate", svc.authorized(svc.simulateTemplateDraft))
	root.POST("/open/v1/templates/{templateId}/draft:publish", svc.authorized(svc.publishTemplateDraft))
	root.GET("/open/v1/templates/{templateId}/releases", svc.authorized(svc.templateReleases))
	root.GET("/open/v1/templates/{templateId}/releases/{revision}", svc.authorized(svc.templateRelease))
	root.GET("/open/v1/templates/{templateId}/upgrade-projects", svc.authorized(svc.templateUpgradeProjects))
	root.POST("/open/v1/templates/{templateId}/upgrade-projects:preview", svc.authorized(svc.previewTemplateUpgrade))
	root.POST("/open/v1/templates/{templateId}/upgrade-projects:apply", svc.authorized(svc.applyTemplateUpgrade))
	root.GET("/open/v1/projects/{projectId}/workspace", svc.authorized(svc.workspace))
	root.GET("/open/v1/projects/{projectId}/members", svc.authorized(svc.projectMembers))
	root.POST("/open/v1/projects/{projectId}/permissions:preview", svc.authorized(svc.previewProjectPermissions))
	root.GET("/open/v1/projects/{projectId}/permission-groups", svc.authorized(svc.projectPermissionGroups))
	root.GET("/open/v1/projects/{projectId}/member-candidates", svc.authorized(svc.memberCandidates))
	root.PUT("/open/v1/projects/{projectId}/members/{memberId}", svc.authorized(svc.setProjectMember))
	root.DELETE("/open/v1/projects/{projectId}/members/{memberId}", svc.authorized(svc.removeProjectMember))
	root.GET("/open/v1/projects/{projectId}/views", svc.authorized(svc.views))
	root.GET("/open/v1/projects/{projectId}/view-recycle-bin", svc.authorized(svc.viewRecycleBin))
	root.POST("/open/v1/projects/{projectId}/view-recycle-bin/{viewId}:restore", svc.authorized(svc.restoreViewFromRecycleBin))
	root.POST("/open/v1/projects/{projectId}/views", svc.authorized(svc.createView))
	root.GET("/open/v1/projects/{projectId}/views/{viewId}", svc.authorized(svc.view))
	root.PUT("/open/v1/projects/{projectId}/views/{viewId}", svc.authorized(svc.updateView))
	root.GET("/open/v1/projects/{projectId}/views/{viewId}/access", svc.authorized(svc.projectViewAccess))
	root.PUT("/open/v1/projects/{projectId}/views/{viewId}/access", svc.authorized(svc.updateProjectViewAccess))
	root.PATCH("/open/v1/projects/{projectId}/views/{viewId}/fixed-membership", svc.authorized(svc.updateFixedViewMembership))
	root.DELETE("/open/v1/projects/{projectId}/views/{viewId}", svc.authorized(svc.deleteView))
	root.GET("/open/v1/projects/{projectId}/views/{viewId}/charts", svc.authorizedForMemberOrApplication(svc.projectViewMetricCharts))
	root.POST("/open/v1/projects/{projectId}/views/{viewId}/charts", svc.authorized(svc.createProjectViewMetricChart))
	root.GET("/open/v1/projects/{projectId}/views/{viewId}/charts/recycle-bin", svc.authorized(svc.projectViewMetricChartRecycleBin))
	root.GET("/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", svc.authorizedForMemberOrApplication(svc.projectViewMetricChart))
	root.PUT("/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", svc.authorized(svc.updateProjectViewMetricChart))
	root.DELETE("/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", svc.authorized(svc.deleteProjectViewMetricChart))
	root.POST("/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:restore", svc.authorized(svc.restoreProjectViewMetricChartFromRecycleBin))
	root.POST("/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:query", svc.authorizedForMemberOrApplication(svc.queryProjectViewMetricChart))
	root.POST("/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:drilldown", svc.authorizedForMemberOrApplication(svc.drilldownProjectViewMetricChart))
	root.GET("/open/v1/projects/{projectId}/metric-boards", svc.authorizedForMemberOrApplication(svc.metricBoards))
	root.POST("/open/v1/projects/{projectId}/metric-boards", svc.authorized(svc.createMetricBoard))
	root.GET("/open/v1/projects/{projectId}/metric-boards/recycle-bin", svc.authorized(svc.metricBoardRecycleBin))
	root.GET("/open/v1/spaces/{spaceId}/metric-boards", svc.authorized(svc.metricBoards))
	root.POST("/open/v1/spaces/{spaceId}/metric-boards", svc.authorized(svc.createMetricBoard))
	root.GET("/open/v1/spaces/{spaceId}/metric-boards/recycle-bin", svc.authorized(svc.metricBoardRecycleBin))
	root.GET("/open/v1/metric-boards/{boardId}", svc.authorizedForMemberOrApplication(svc.metricBoard))
	root.PUT("/open/v1/metric-boards/{boardId}", svc.authorized(svc.updateMetricBoard))
	root.DELETE("/open/v1/metric-boards/{boardId}", svc.authorized(svc.deleteMetricBoard))
	root.POST("/open/v1/metric-boards/{boardId}:restore", svc.authorized(svc.restoreMetricBoardFromRecycleBin))
	root.GET("/open/v1/metric-boards/{boardId}/access", svc.authorized(svc.metricBoardAccess))
	root.PUT("/open/v1/metric-boards/{boardId}/access", svc.authorized(svc.updateMetricBoardAccess))
	root.GET("/open/v1/metric-boards/{boardId}/charts", svc.authorizedForMemberOrApplication(svc.metricBoardCharts))
	root.POST("/open/v1/metric-boards/{boardId}/charts", svc.authorized(svc.createMetricBoardChart))
	root.GET("/open/v1/metric-boards/{boardId}/charts/recycle-bin", svc.authorized(svc.metricBoardChartRecycleBin))
	root.GET("/open/v1/metric-boards/{boardId}/charts/{chartId}", svc.authorizedForMemberOrApplication(svc.metricBoardChart))
	root.PUT("/open/v1/metric-boards/{boardId}/charts/{chartId}", svc.authorized(svc.updateMetricBoardChart))
	root.DELETE("/open/v1/metric-boards/{boardId}/charts/{chartId}", svc.authorized(svc.deleteMetricBoardChart))
	root.POST("/open/v1/metric-boards/{boardId}/charts/{chartId}:restore", svc.authorized(svc.restoreMetricBoardChartFromRecycleBin))
	root.POST("/open/v1/metric-boards/{boardId}/charts/{chartId}:query", svc.authorizedForMemberOrApplication(svc.queryMetricBoardChart))
	root.POST("/open/v1/metric-boards/{boardId}/charts/{chartId}:drilldown", svc.authorizedForMemberOrApplication(svc.drilldownMetricBoardChart))
	root.POST("/open/v1/metric-chart-snapshots:refresh", svc.authorized(svc.refreshMetricChartSnapshot))
	root.POST("/open/v1/metric-chart-snapshots:history", svc.authorizedForMemberOrApplication(svc.metricChartSnapshotHistory))
	root.GET("/open/v1/metric-chart-snapshots/{snapshotId}", svc.authorizedForMemberOrApplication(svc.metricChartSnapshot))
	root.POST("/open/v1/metric-charts:export", svc.authorizedForMemberOrApplication(svc.exportMetricChartCSV))
	root.GET("/open/v1/projects/{projectId}/task-templates", svc.authorizedForMemberOrApplication(svc.taskTemplates))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:apply", svc.authorizedForMemberOrApplication(svc.applyTaskTemplate))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:preview-schedule", svc.authorizedForMemberOrApplication(svc.previewTaskTemplateSchedule))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan", svc.authorizedForMemberOrApplication(svc.recordPlan))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/plan", svc.authorizedForMemberOrApplication(svc.updateRecordPlan))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/personal-plan", svc.authorizedForMemberOrApplication(svc.getRecordNodePersonalPlan))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/personal-plan", svc.authorized(svc.updateRecordNodePersonalPlan))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/tasks", svc.authorizedForMemberOrApplication(svc.listRecordNodeTasks))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node", svc.authorizedForMemberOrApplication(svc.setRecordTaskNode))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/plan/date-rules", svc.authorizedForMemberOrApplication(svc.updateRecordPlanDateRules))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/plan/task-dependencies/{taskId}", svc.authorizedForMemberOrApplication(svc.updateRecordPlanTaskDependencies))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/plan/activity-dependencies", svc.authorizedForMemberOrApplication(svc.updateRecordPlanActivityDependencies))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies", svc.authorizedForMemberOrApplication(svc.listCrossProjectPlanDependencies))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies", svc.authorizedForMemberOrApplication(svc.updateCrossProjectPlanDependency))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules", svc.authorizedForMemberOrApplication(svc.listCrossProjectPlanDateRules))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules", svc.authorizedForMemberOrApplication(svc.updateCrossProjectPlanDateRule))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules:apply-presets", svc.authorizedForMemberOrApplication(svc.applyRecordPlanCrossProjectDateRulePresets))
	root.POST("/open/v1/cross-project-plan-schedules:preview", svc.authorizedForMemberOrApplication(svc.previewCrossProjectPlanSchedule))
	root.POST("/open/v1/cross-project-plan-schedules:apply", svc.authorizedForMemberOrApplication(svc.applyCrossProjectPlanSchedule))
	root.POST("/open/v1/cross-project-plan-schedules:undo", svc.authorizedForMemberOrApplication(svc.undoCrossProjectPlanSchedule))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan/schedule-scope", svc.authorizedForMemberOrApplication(svc.discoverRecordPlanScheduleScope))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:preview", svc.authorizedForMemberOrApplication(svc.previewRecordPlanSchedule))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:apply", svc.authorizedForMemberOrApplication(svc.applyRecordPlanSchedule))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:undo", svc.authorizedForMemberOrApplication(svc.undoRecordPlanSchedule))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan/draft", svc.authorizedForMemberOrApplication(svc.recordPlanDraft))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/plan/draft", svc.authorizedForMemberOrApplication(svc.saveRecordPlanDraft))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/draft:reset", svc.authorizedForMemberOrApplication(svc.resetRecordPlanDraft))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/draft:preview", svc.authorizedForMemberOrApplication(svc.previewRecordPlanDraft))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/draft:publish", svc.authorizedForMemberOrApplication(svc.publishRecordPlanDraft))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan/baselines", svc.authorizedForMemberOrApplication(svc.listRecordPlanBaselines))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/baselines", svc.authorized(svc.createRecordPlanBaseline))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", svc.authorizedForMemberOrApplication(svc.recordPlanBaseline))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", svc.authorized(svc.updateRecordPlanBaseline))
	root.DELETE("/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", svc.authorized(svc.deleteRecordPlanBaseline))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/plan/baselines:compare", svc.authorizedForMemberOrApplication(svc.compareRecordPlanBaselines))
	root.POST("/open/v1/projects/{projectId}/plan-baselines:batch-create", svc.authorized(svc.batchCreateRecordPlanBaselines))
	root.POST("/open/v1/projects/{projectId}/records", svc.authorizedForMemberOrApplication(svc.createRecord))
	root.GET("/open/v1/projects/{projectId}/records", svc.authorizedForMemberOrApplication(svc.listRecords))
	root.POST("/open/v1/projects/{projectId}/records:query", svc.authorizedForMemberOrApplication(svc.queryRecords))
	root.POST("/open/v1/records:query", svc.authorizedForMemberOrApplication(svc.queryRecordsAcrossProjects))
	root.POST("/open/v1/search", svc.authorizedForMemberOrApplication(svc.globalSearch))
	root.GET("/open/v1/search:suggest", svc.authorizedForMemberOrApplication(svc.suggestSearch))
	root.POST("/open/v1/projects/{projectId}/records/batch-update:preview", svc.authorizedForMemberOrApplication(svc.previewRecordBatchUpdate))
	root.POST("/open/v1/projects/{projectId}/records/batch-update:apply", svc.authorizedForMemberOrApplication(svc.applyRecordBatchUpdate))
	root.POST("/open/v1/projects/{projectId}/records/batch-transition:preview", svc.authorized(svc.previewRecordBatchTransition))
	root.POST("/open/v1/projects/{projectId}/records/batch-transition:apply", svc.authorized(svc.applyRecordBatchTransition))
	root.POST("/open/v1/projects/{projectId}/records/batch-node-action:preview", svc.authorized(svc.previewRecordBatchNodeAction))
	root.POST("/open/v1/projects/{projectId}/records/batch-node-action:apply", svc.authorized(svc.applyRecordBatchNodeAction))
	root.POST("/open/v1/projects/{projectId}/records/batch-lifecycle:preview", svc.authorized(svc.previewRecordBatchLifecycle))
	root.POST("/open/v1/projects/{projectId}/records/batch-lifecycle:apply", svc.authorized(svc.applyRecordBatchLifecycle))
	root.POST("/open/v1/projects/{projectId}/records:export", svc.authorizedForMemberOrApplication(svc.exportRecords))
	root.GET("/open/v1/projects/{projectId}/record-import-template", svc.authorizedForMemberOrApplication(svc.recordImportTemplate))
	root.POST("/open/v1/projects/{projectId}/record-imports", svc.authorizedForMemberOrApplication(svc.createRecordImport))
	root.GET("/open/v1/projects/{projectId}/record-imports/{importId}", svc.authorizedForMemberOrApplication(svc.recordImport))
	root.PUT("/open/v1/projects/{projectId}/record-imports/{importId}/mapping", svc.authorizedForMemberOrApplication(svc.updateRecordImportMapping))
	root.POST("/open/v1/projects/{projectId}/record-imports/{importId}:preview", svc.authorizedForMemberOrApplication(svc.previewRecordImport))
	root.POST("/open/v1/projects/{projectId}/record-imports/{importId}:apply", svc.authorizedForMemberOrApplication(svc.applyRecordImport))
	root.POST("/open/v1/projects/{projectId}/record-imports/{importId}:cancel", svc.authorizedForMemberOrApplication(svc.cancelRecordImport))
	root.GET("/open/v1/projects/{projectId}/record-imports/{importId}/errors", svc.authorizedForMemberOrApplication(svc.recordImportErrors))
	root.POST("/open/v1/projects/{projectId}/records/workflow-migrations:preview", svc.authorized(svc.previewRecordWorkflowMigration))
	root.POST("/open/v1/projects/{projectId}/records/workflow-migrations:apply", svc.authorized(svc.applyRecordWorkflowMigration))
	root.GET("/open/v1/projects/{projectId}/record-schema", svc.authorizedForMemberOrApplication(svc.projectRecordSchema))
	root.GET("/open/v1/projects/{projectId}/workload-source-options", svc.authorized(svc.panoramaWorkloadSourceOptions))
	root.GET("/open/v1/projects/{projectId}/record-types/{typeId}/create-form", svc.authorizedForMemberOrApplication(svc.createRecordForm))
	root.GET("/open/v1/projects/{projectId}/records/archived", svc.authorized(svc.archivedRecords))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}", svc.authorizedForMemberOrApplication(svc.record))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/cross-space-links", svc.authorizedForMemberOrApplication(svc.listCrossSpaceRecordLinks))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/cross-space-related-view-create-options", svc.authorizedForMemberOrApplication(svc.listCrossSpaceRelatedViewCreateOptions))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/cross-space-links", svc.authorizedForMemberOrApplication(svc.createCrossSpaceRecordLink))
	root.DELETE("/open/v1/projects/{projectId}/records/{recordId}/cross-space-links/{linkId}", svc.authorizedForMemberOrApplication(svc.deleteCrossSpaceRecordLink))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/cross-space-link-candidates", svc.authorizedForMemberOrApplication(svc.listCrossSpaceLinkCandidates))
	root.POST("/open/v1/projects/{projectId}/attachments", svc.authorizedForMemberOrApplication(svc.uploadWorkItemAttachment))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/attachments/{attachmentId}", svc.authorizedForMemberOrApplication(svc.downloadWorkItemAttachment))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}", svc.authorizedForMemberOrApplication(svc.updateRecord))
	root.DELETE("/open/v1/projects/{projectId}/records/{recordId}", svc.authorized(svc.deleteRecord))
	root.GET("/open/v1/projects/{projectId}/record-recycle-bin", svc.authorized(svc.recordRecycleBin))
	root.POST("/open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore", svc.authorized(svc.restoreRecordFromRecycleBin))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/detail-form", svc.authorizedForMemberOrApplication(svc.recordDetailForm))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/charts", svc.authorizedForMemberOrApplication(svc.recordDetailMetricCharts))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/charts/{chartId}:query", svc.authorizedForMemberOrApplication(svc.queryRecordDetailMetricChart))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/charts/{chartId}:drilldown", svc.authorizedForMemberOrApplication(svc.drilldownRecordDetailMetricChart))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/rollups", svc.authorizedForMemberOrApplication(svc.recordRollups))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/node-flow", svc.authorized(svc.recordNodeFlow))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:act", svc.authorized(svc.actOnRecordNode))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-elements:trim", svc.authorized(svc.trimRecordReviewElement))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-elements:add", svc.authorized(svc.addRecordReviewElement))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-issues", svc.authorized(svc.raiseRecordReviewIssue))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-issues", svc.authorizedForMemberOrApplication(svc.listRecordReviewIssues))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/assignees", svc.authorized(svc.setRecordNodeAssignees))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}:archive", svc.authorized(svc.setRecordArchived(true)))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}:restore", svc.authorized(svc.setRecordArchived(false)))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/history", svc.authorized(svc.recordHistory))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/comments", svc.authorized(svc.recordComments))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/followers", svc.authorized(svc.recordFollowers))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", svc.authorized(svc.setRecordFollower(true)))
	root.DELETE("/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", svc.authorized(svc.setRecordFollower(false)))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/comments", svc.authorized(svc.createRecordComment))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", svc.authorized(svc.recordComment))
	root.PATCH("/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", svc.authorized(svc.updateRecordComment))
	root.DELETE("/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", svc.authorized(svc.deleteRecordComment))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/time-entries", svc.authorized(svc.listWorkTimeEntries))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/time-entries/summary", svc.authorized(svc.workTimeSummary))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/time-entries", svc.authorized(svc.createWorkTimeEntry))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}", svc.authorized(svc.updateWorkTimeEntry))
	root.DELETE("/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}", svc.authorized(svc.voidWorkTimeEntry))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/links", svc.authorizedForMemberOrApplication(svc.listRecordLinks))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}", svc.authorizedForMemberOrApplication(svc.readRecordRelatedView))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}:query", svc.authorizedForMemberOrApplication(svc.queryRecordRelatedView))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", svc.authorized(svc.getRecordRelatedViewSettings))
	root.PUT("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", svc.authorized(svc.putRecordRelatedViewSettings))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:attach", svc.authorizedForMemberOrApplication(svc.attachRecordRelatedViewItems))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:preview-attach", svc.authorizedForMemberOrApplication(svc.previewRecordRelatedViewAttach))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}/create-options", svc.authorizedForMemberOrApplication(svc.localRelatedViewCreateOptions))
	root.POST("/open/v1/projects/{projectId}/records/{recordId}/links", svc.authorizedForMemberOrApplication(svc.createRecordLinkFromView))
	root.GET("/open/v1/projects/{projectId}/records/{recordId}/link-candidates", svc.authorizedForMemberOrApplication(svc.listRecordLinkCandidates))
	root.POST("/open/v1/projects/{projectId}/links", svc.authorizedForMemberOrApplication(svc.createLink))
	root.DELETE("/open/v1/projects/{projectId}/links/{relationId}/{sourceId}/{targetId}", svc.authorizedForMemberOrApplication(svc.deleteLink))
	root.POST("/open/v1/projects/{projectId}/links/{relationId}:replace", svc.authorizedForMemberOrApplication(svc.replaceLink))
	root.GET("/open/v1/projects/{projectId}/automation-templates", svc.authorized(svc.listProjectAutomationTemplates))
	root.GET("/open/v1/projects/{projectId}/automation-executors", svc.authorized(svc.listProjectAutomationExecutors))
	root.POST("/open/v1/projects/{projectId}/automation-templates/{presetId}:activate", svc.authorized(svc.activateProjectAutomationTemplate))
	root.GET("/open/v1/projects/{projectId}/automation-rules", svc.authorized(svc.listAutomationRules))
	root.GET("/open/v1/projects/{projectId}/notification-channels", svc.authorized(svc.listProjectNotificationChannels))
	root.GET("/open/v1/projects/{projectId}/automation-rules/{ruleId}", svc.authorized(svc.getAutomationRule))
	root.GET("/open/v1/projects/{projectId}/automation-rules/{ruleId}/revisions/{revision}", svc.authorized(svc.getAutomationRuleRevision))
	root.PUT("/open/v1/projects/{projectId}/automation-rules/{ruleId}", svc.authorized(svc.putAutomationRule))
	root.DELETE("/open/v1/projects/{projectId}/automation-rules/{ruleId}", svc.authorized(svc.deleteAutomationRule))
	root.POST("/open/v1/projects/{projectId}/automation-rules/{ruleId}:pause", svc.authorized(svc.pauseAutomationRule))
	root.POST("/open/v1/projects/{projectId}/automation-rules/{ruleId}:preview", svc.authorized(svc.previewAutomationRule))
	root.GET("/open/v1/projects/{projectId}/automation-rules/{ruleId}/runs", svc.authorized(svc.listAutomationRuns))
	root.GET("/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-preview", svc.authorized(svc.previewAutomationCollection))
	root.GET("/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-batches", svc.authorized(svc.listAutomationCollectionBatches))
	return nil
}

func (s service) authorized(handle func(kratoshttp.Context, store.Principal) error) kratoshttp.HandlerFunc {
	return s.authorize(func(ctx kratoshttp.Context, actor store.Principal, _ string) error { return handle(ctx, actor) }, false)
}

func (s service) authorizedForMemberOrApplication(handle func(kratoshttp.Context, store.Principal) error) kratoshttp.HandlerFunc {
	return s.authorize(func(ctx kratoshttp.Context, actor store.Principal, _ string) error { return handle(ctx, actor) }, true)
}

// authorizedForSession admits only a signed-in person. Operations that mint or change credentials
// must stay out of reach of an access token, which is itself a minted credential.
func (s service) authorizedForSession(handle func(kratoshttp.Context, store.Principal, string) error) kratoshttp.HandlerFunc {
	return s.authorize(func(ctx kratoshttp.Context, actor store.Principal, sessionToken string) error {
		if sessionToken == "" {
			return writeError(ctx, http.StatusForbidden, "session_required", "sign in with a browser session to manage credentials")
		}
		return handle(ctx, actor, sessionToken)
	}, false)
}

func (s service) authorize(handle func(kratoshttp.Context, store.Principal, string) error, allowApplication bool) kratoshttp.HandlerFunc {
	return func(ctx kratoshttp.Context) error {
		requestID, err := ensureRequestID(ctx)
		if err != nil {
			return s.storeError(ctx, "", err)
		}
		ctx.Response().Header().Set("Cache-Control", "no-store")
		actor, sessionToken, err := s.authenticate(ctx, ctx.Request())
		if errors.Is(err, errUnauthenticated) {
			ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
			return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid session or bearer credential is required")
		}
		if err != nil {
			return s.storeError(ctx, requestID, err)
		}
		captureAccessLogActor(ctx, actor)
		if actor.IsApplication() && !allowApplication {
			return writeError(ctx, http.StatusForbidden, "application_operation_forbidden", "this operation requires a member identity")
		}
		if !isReadMethod(ctx.Request().Method) && sessionToken != "" && !validSessionCSRF(ctx.Request(), sessionToken) {
			return writeError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
		}
		for name, values := range ctx.Vars() {
			if len(values) != 1 || !validPathIdentifier(name, values[0]) {
				return writeError(ctx, http.StatusBadRequest, "invalid_path", "invalid resource identifier")
			}
		}
		captureAccessLogResources(ctx)
		actor.RequestID = requestID
		return handle(ctx, actor, sessionToken)
	}
}

var errUnauthenticated = errors.New("invalid or missing authentication credential")

func (s service) authenticate(ctx context.Context, request *http.Request) (store.Principal, string, error) {
	values := request.Header.Values("Authorization")
	if len(values) == 0 {
		cookies := request.CookiesNamed(s.sessionCookieName())
		if len(cookies) != 1 {
			return store.Principal{}, "", errUnauthenticated
		}
		session, err := s.readMemberSession(ctx, cookies[0].Value)
		if err != nil {
			return store.Principal{}, "", err
		}
		return store.Principal{TenantID: session.TenantID, MemberID: session.MemberID}, cookies[0].Value, nil
	}
	if len(values) != 1 {
		return store.Principal{}, "", errUnauthenticated
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return store.Principal{}, "", errUnauthenticated
	}
	var actor store.Principal
	var err error
	switch {
	case strings.HasPrefix(token, store.MemberAccessTokenPrefix):
		actor, err = s.storage.ResolveMemberAccessToken(ctx, token)
	case strings.HasPrefix(token, store.ApplicationTokenPrefix):
		actor, err = s.storage.ResolveApplicationToken(ctx, token)
	default:
		return store.Principal{}, "", errUnauthenticated
	}
	var domain *store.Error
	if errors.As(err, &domain) && domain.Status == http.StatusUnauthorized {
		return store.Principal{}, "", errUnauthenticated
	}
	return actor, "", err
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
	result, err := s.storage.CreateRecord(ctx, actor, projectID, input, key)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (s service) updateRecord(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.UpdateRecordInput](ctx, maxRecordValueJSONBody, validateUpdateRecordJSON)
	if !ok {
		return nil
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
	result, err := s.storage.UpdateRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) record(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.Record(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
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
	var public *store.Error
	if errors.As(err, &public) && public.Status >= 400 && public.Status < 500 {
		switch {
		case public.Status == http.StatusUnauthorized:
			ctx.Response().Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		case public.Code == "insufficient_scope":
			ctx.Response().Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		}
		return writeErrorWithDetails(ctx, public.Status, public.Code, public.Message, public.Details)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return writeError(ctx, http.StatusGatewayTimeout, "timeout", "the request timed out")
	case errors.Is(err, context.Canceled):
		return writeError(ctx, http.StatusServiceUnavailable, "cancelled", "the request was cancelled")
	default:
		logRequestFailure(ctx, "API request failed", requestID, err)
		return writeError(ctx, http.StatusInternalServerError, "internal", "an internal error occurred")
	}
}

type projectList struct {
	Items []store.Project `json:"items"`
}

type healthResult struct {
	Status string `json:"status"`
}

type errorResponse struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId,omitempty"`
	Details   any    `json:"details,omitempty"`
}

func writeError(ctx kratoshttp.Context, status int, code, message string) error {
	return writeErrorWithDetails(ctx, status, code, message, nil)
}

func writeErrorWithDetails(ctx kratoshttp.Context, status int, code, message string, details any) error {
	captureAccessLogErrorCode(ctx, code)
	return ctx.JSON(status, errorResponse{
		Code: code, Message: message, RequestID: ctx.Response().Header().Get("X-Request-ID"), Details: details,
	})
}
