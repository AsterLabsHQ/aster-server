// Package planningfixture connects integration tests to the planning domain.
package planningfixture

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	NodeScheduleModeNodeTotal    = planningmodel.NodeScheduleModeNodeTotal
	NodeScheduleModePerPerson    = planningmodel.NodeScheduleModePerPerson
	NodeScheduleModeDynamic      = planningmodel.NodeScheduleModeDynamic
	TaskDependencyFinishToStart  = planningmodel.TaskDependencyFinishToStart
	TaskDependencyFinishToFinish = planningmodel.TaskDependencyFinishToFinish
)

type (
	Service                                         = planning.Service
	ServiceOption                                   = planning.ServiceOption
	HolidayCalendarService                          = planning.HolidayCalendarService
	WorkTimeCollaborators                           = planning.WorkTimeCollaborators
	Actor                                           = planningmodel.Actor
	Writer                                          = planningtx.Writer
	PlanCoreWriter                                  = planningtx.PlanCoreWriter
	ProjectEventWriter                              = planningtx.ProjectEventWriter
	ProjectEventWriterFunc                          = planningtx.ProjectEventWriterFunc
	DateRuleBindingsWriter                          = planningtx.DateRuleBindingsWriter
	DateRuleBindingsCollaborators                   = planningtx.DateRuleBindingsCollaborators
	PersonalPlanContext                             = planningmodel.PersonalPlanContext
	PersonalPlanCollaborators                       = planningtx.PersonalPlanCollaborators
	CrossProjectPlanEndpoint                        = planningmodel.CrossProjectPlanEndpoint
	ProjectCrossProjectDateRuleSlot                 = planningmodel.ProjectCrossProjectDateRuleSlot
	CrossProjectDateRuleBinding                     = planningmodel.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBinding              = planningmodel.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBindings             = planningmodel.ProjectCrossProjectDateRuleBindings
	ReplaceProjectCrossProjectDateRuleBindingsInput = planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput
	DateRuleBindingVersion                          = planningmodel.DateRuleBindingVersion
	WorkItemRevision                                = planningmodel.WorkItemRevision
	NodePersonalPlanRevision                        = planningmodel.NodePersonalPlanRevision
	Schedule                                        = planningmodel.Schedule
	RecordNodeDynamicPlan                           = planningmodel.RecordNodeDynamicPlan
	RecordNodePersonalPlan                          = planningmodel.RecordNodePersonalPlan
	UpdateRecordNodePersonalPlanInput               = planningmodel.UpdateRecordNodePersonalPlanInput
	HolidayCalendar                                 = planningbiz.HolidayCalendar
	HolidayCalendarDay                              = planningbiz.HolidayCalendarDay
	HolidayCalendarSummary                          = planningbiz.HolidayCalendarSummary
	ReplaceHolidayCalendarInput                     = planningbiz.ReplaceHolidayCalendarInput
	RegionalHolidayEntry                            = planningbiz.RegionalHolidayEntry
	RegionalHolidayLookup                           = planningbiz.RegionalHolidayLookup
	TenantWorkCalendar                              = planningbiz.TenantWorkCalendar
	WorkCalendarRule                                = planningbiz.WorkCalendarRule
	WorkCalendarPreviewInput                        = planningbiz.WorkCalendarPreviewInput
	WorkCalendarDay                                 = planningbiz.WorkCalendarDay
	WorkCalendarPreview                             = planningbiz.WorkCalendarPreview
	MemberWorkTime                                  = planningbiz.MemberWorkTime
	MemberWorkTimeAbsence                           = planningbiz.MemberWorkTimeAbsence
	ReplaceMemberWorkTimeInput                      = planningbiz.ReplaceMemberWorkTimeInput
	PlanningTeamSummary                             = planningbiz.PlanningTeamSummary
	PlanningTeam                                    = planningbiz.PlanningTeam
	CreatePlanningTeamInput                         = planningbiz.CreatePlanningTeamInput
	UpdatePlanningTeamInput                         = planningbiz.UpdatePlanningTeamInput
	WorkTimeEntry                                   = planningbiz.WorkTimeEntry
	CreateWorkTimeEntryInput                        = planningbiz.CreateWorkTimeEntryInput
	UpdateWorkTimeEntryInput                        = planningbiz.UpdateWorkTimeEntryInput
	WorkTimeEntryListInput                          = planningbiz.WorkTimeEntryListInput
	WorkTimeEntryPage                               = planningbiz.WorkTimeEntryPage
	MyWorkTimeOverview                              = planningbiz.MyWorkTimeOverview
	MyWorkTimeDay                                   = planningbiz.MyWorkTimeDay
	MyWorkTimeEntry                                 = planningbiz.MyWorkTimeEntry
	WorkTimeSummaryInput                            = planningbiz.WorkTimeSummaryInput
	WorkTimeSummary                                 = planningbiz.WorkTimeSummary
	WorkTimeSummaryGroup                            = planningbiz.WorkTimeSummaryGroup
	TaskTemplate                                    = configmodel.TaskTemplate
	TaskTemplateItem                                = configmodel.TaskTemplateItem
	TaskTemplateNodeDependency                      = configmodel.TaskTemplateNodeDependency
	TaskTemplateScheduleRule                        = configmodel.TaskTemplateScheduleRule
	TaskTemplateScheduleEndpoint                    = configmodel.TaskTemplateScheduleEndpoint
	TaskTemplateCreateCondition                     = configmodel.TaskTemplateCreateCondition
	TaskTemplateInitialLink                         = configmodel.TaskTemplateInitialLink
	TaskTemplateCatalog                             = planningbiz.TaskTemplateCatalog
	TaskTemplateScheduleInput                       = planningbiz.TaskTemplateScheduleInput
	TaskTemplateScheduleItem                        = planning.TaskTemplateScheduleItem
	TaskTemplateSchedulePreview                     = planningbiz.TaskTemplateSchedulePreview
	TaskTemplateItemAssignments                     = planning.TaskTemplateItemAssignments
	ApplyTaskTemplateInput                          = planningbiz.ApplyTaskTemplateInput
	ApplyTaskTemplateResult                         = planningbiz.ApplyTaskTemplateResult
	RecordTaskNodeBindingRevision                   = planning.RecordTaskNodeBindingRevision
	RecordNodeTask                                  = planning.RecordNodeTask
	RecordNodeTasks                                 = planningbiz.RecordNodeTasks
	SetRecordTaskNodeInput                          = planningbiz.SetRecordTaskNodeInput
	RecordTaskNodeBinding                           = planningbiz.RecordTaskNodeBinding
	PlanSettingsRevision                            = planning.PlanSettingsRevision
	PlanActivityRevision                            = planningbiz.PlanActivityRevision
	TaskDependency                                  = planningbiz.TaskDependency
	PlanActivityDependency                          = planningbiz.PlanActivityDependency
	RecordPlanNodeSchedule                          = planning.RecordPlanNodeSchedule
	RecordPlanMilestone                             = planning.RecordPlanMilestone
	RecordPlanDateRule                              = planningbiz.RecordPlanDateRule
	RecordPlanSettings                              = planningbiz.RecordPlanSettings
	RecordPlanSettingsView                          = planningbiz.RecordPlanSettingsView
	RecordPlanOptions                               = planningbiz.RecordPlanOptions
	RecordPlan                                      = planningbiz.RecordPlan
	RecordPlanRow                                   = planningbiz.RecordPlanRow
	RecordPlanDeliverableOptions                    = planningbiz.RecordPlanDeliverableOptions
	RecordPlanDeliverableField                      = planningbiz.RecordPlanDeliverableField
	RecordPlanDeliverableRelation                   = planningbiz.RecordPlanDeliverableRelation
	RecordPlanGeneratedDeliverable                  = planningbiz.RecordPlanGeneratedDeliverable
	RecordPlanPendingDateRules                      = planningbiz.RecordPlanPendingDateRules
	RecordPlanCriticalPath                          = planningbiz.RecordPlanCriticalPath
	RecordPlanRowCriticalPath                       = planningbiz.RecordPlanRowCriticalPath
	RecordPlanActivityRevisionResult                = planningbiz.RecordPlanActivityRevisionResult
	UpdateRecordPlanInput                           = planningbiz.UpdateRecordPlanInput
	UpdateRecordPlanTaskDependenciesInput           = planningbiz.UpdateRecordPlanTaskDependenciesInput
	RecordPlanTaskDependencyResult                  = planningbiz.RecordPlanTaskDependencyResult
	UpdateRecordPlanActivityDependenciesInput       = planningbiz.UpdateRecordPlanActivityDependenciesInput
	RecordPlanActivityDependencyResult              = planningbiz.RecordPlanActivityDependencyResult
	UpdateRecordPlanDateRulesInput                  = planningbiz.UpdateRecordPlanDateRulesInput
	UpdateRecordPlanDateRulesResult                 = planningbiz.UpdateRecordPlanDateRulesResult
	RecordPlanBaselineSummary                       = planningbiz.RecordPlanBaselineSummary
	RecordPlanBaselineList                          = planningbiz.RecordPlanBaselineList
	RecordPlanBaselineRow                           = planning.RecordPlanBaselineRow
	RecordPlanBaseline                              = planningbiz.RecordPlanBaseline
	CreateRecordPlanBaselineInput                   = planningbiz.CreateRecordPlanBaselineInput
	UpdateRecordPlanBaselineInput                   = planningbiz.UpdateRecordPlanBaselineInput
	BatchCreateRecordPlanBaselinesInput             = planningbiz.BatchCreateRecordPlanBaselinesInput
	BatchCreateRecordPlanBaselinesResult            = planningbiz.BatchCreateRecordPlanBaselinesResult
	CompareRecordPlanBaselinesInput                 = planningbiz.CompareRecordPlanBaselinesInput
	RecordPlanBaselineCompareRow                    = planning.RecordPlanBaselineCompareRow
	RecordPlanBaselineCompareSummary                = planning.RecordPlanBaselineCompareSummary
	RecordPlanBaselineCompareResult                 = planningbiz.RecordPlanBaselineCompareResult
	RecordPlanDraftRevision                         = planningbiz.RecordPlanDraftRevision
	RecordPlanDraftDates                            = planningbiz.RecordPlanDraftDates
	RecordPlanDraftEstimate                         = planningbiz.RecordPlanDraftEstimate
	RecordPlanDraftDeliverableLink                  = planningbiz.RecordPlanDraftDeliverableLink
	RecordPlanDraftDeliverables                     = planningbiz.RecordPlanDraftDeliverables
	RecordPlanDraftEdit                             = planningbiz.RecordPlanDraftEdit
	RecordPlanDraft                                 = planningbiz.RecordPlanDraft
	SaveRecordPlanDraftInput                        = planningbiz.SaveRecordPlanDraftInput
	ResetRecordPlanDraftInput                       = planningbiz.ResetRecordPlanDraftInput
	PreviewRecordPlanDraftInput                     = planningbiz.PreviewRecordPlanDraftInput
	PublishRecordPlanDraftInput                     = planningbiz.PublishRecordPlanDraftInput
	RecordPlanDraftDifference                       = planningbiz.RecordPlanDraftDifference
	RecordPlanDraftPreview                          = planningbiz.RecordPlanDraftPreview
	RecordPlanDraftPublishResult                    = planningbiz.RecordPlanDraftPublishResult
	RecordPlanScheduleChange                        = planning.RecordPlanScheduleChange
	RecordPlanScheduleDuration                      = planningbiz.RecordPlanScheduleDuration
	RecordPlanScheduleInput                         = planningbiz.RecordPlanScheduleInput
	RecordPlanScheduleItem                          = planning.RecordPlanScheduleItem
	RecordPlanSchedulePreview                       = planningbiz.RecordPlanSchedulePreview
	RecordPlanScheduleApplyResult                   = planningbiz.RecordPlanScheduleApplyResult
	ApplyRecordPlanScheduleInput                    = planningbiz.ApplyRecordPlanScheduleInput
	RecordPlanScheduleScope                         = planningbiz.RecordPlanScheduleScope
	RecordPlanScheduleScopePlan                     = planning.RecordPlanScheduleScopePlan
	RecordPlanScheduleScopeActivity                 = planning.RecordPlanScheduleScopeActivity
	CrossProjectPlanReference                       = planning.CrossProjectPlanReference
	CrossProjectPlanScheduleDuration                = planning.CrossProjectPlanScheduleDuration
	CrossProjectPlanScheduleChange                  = planning.CrossProjectPlanScheduleChange
	CrossProjectPlanScheduleInput                   = planningbiz.CrossProjectPlanScheduleInput
	CrossProjectPlanSchedulePreview                 = planningbiz.CrossProjectPlanSchedulePreview
	CrossProjectPlanSchedulePlanPreview             = planning.CrossProjectPlanSchedulePlanPreview
	CrossProjectPlanScheduleItem                    = planning.CrossProjectPlanScheduleItem
	ApplyCrossProjectPlanScheduleInput              = planningbiz.ApplyCrossProjectPlanScheduleInput
	CrossProjectPlanScheduleApplyResult             = planningbiz.CrossProjectPlanScheduleApplyResult
	CrossProjectPlanSchedulePlanResult              = planning.CrossProjectPlanSchedulePlanResult
	RecordPlanPlannedDuration                       = planningbiz.RecordPlanPlannedDuration
	CrossProjectPlanDependency                      = planning.CrossProjectPlanDependency
	CrossProjectPlanDependencyQuery                 = planningbiz.CrossProjectPlanDependencyQuery
	CrossProjectPlanDependencyPage                  = planningbiz.CrossProjectPlanDependencyPage
	UpdateCrossProjectPlanDependencyInput           = planningbiz.UpdateCrossProjectPlanDependencyInput
	CrossProjectPlanDateRule                        = planning.CrossProjectPlanDateRule
	CrossProjectPlanDateRuleQuery                   = planningbiz.CrossProjectPlanDateRuleQuery
	CrossProjectPlanDateRulePage                    = planningbiz.CrossProjectPlanDateRulePage
	UpdateCrossProjectPlanDateRuleInput             = planningbiz.UpdateCrossProjectPlanDateRuleInput
	RecordPlanCrossProjectDateRulePresetBinding     = planning.RecordPlanCrossProjectDateRulePresetBinding
	ApplyRecordPlanCrossProjectDateRulePresetsInput = planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput
	RecordPlanCrossProjectDateRulePresetsResult     = planningbiz.RecordPlanCrossProjectDateRulePresetsResult
	PendingDateRuleRevision                         = planningbiz.PendingDateRuleRevision
	Record                                          = workitemmodel.Record
)

func New(conn *sql.DB, collaborators WorkTimeCollaborators, opts ...ServiceOption) *Service {
	options := append([]ServiceOption{planning.WithAutomationWriter(automation.Writer())}, opts...)
	return planning.NewService(platformdb.NewTxManager(conn), collaborators, options...)
}

func WithWorkItemWriter(writer workitemtx.Writer) ServiceOption {
	return planning.WithWorkItemWriter(writer)
}

func WithProjectEvents(writer ProjectEventWriter) ServiceOption {
	return planning.WithProjectEvents(writer)
}

func WithDateRuleBindingsCollaborators(collaborators DateRuleBindingsCollaborators) ServiceOption {
	return planning.WithDateRuleBindingsCollaborators(collaborators)
}

func WithPersonalPlanCollaborators(collaborators PersonalPlanCollaborators) ServiceOption {
	return planning.WithPersonalPlanCollaborators(collaborators)
}

func SeedBuiltinHolidayCalendars(ctx context.Context, tx *sql.Tx) error {
	return planning.SeedBuiltinHolidayCalendars(ctx, tx)
}

func LoadRegionalHolidayLookupTx(ctx context.Context, tx *sql.Tx, region string) (*RegionalHolidayLookup, error) {
	return planning.LoadRegionalHolidayLookupTx(ctx, tx, region)
}

func NormalizeTenantWorkCalendar(input TenantWorkCalendar) (TenantWorkCalendar, error) {
	return planningbiz.NormalizeTenantWorkCalendar(input)
}

func NormalizeMemberWorkTimeInput(input ReplaceMemberWorkTimeInput) (ReplaceMemberWorkTimeInput, error) {
	return planningbiz.NormalizeMemberWorkTimeInput(input)
}

// Subject constructs an authz.Subject from test credentials without failing on
// intentionally malformed/application test inputs (mirrors Principal.AuthorizationSubject).
func Subject(tenantID, memberID, appID, installationID string) authz.Subject {
	if appID != "" || installationID != "" {
		if appID == "" {
			appID = "test-application"
		}
		if installationID == "" {
			installationID = "test-installation"
		}
		subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
		if err == nil {
			return subject
		}
		return authz.Subject{}
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err == nil {
		return subject
	}
	return authz.Subject{}
}

// ScheduleCommands exposes the production plan publication and apply use cases.
func ScheduleCommands(conn *sql.DB, svc *Service) *planningbiz.Usecase {
	return planningbiz.NewUsecase(svc)
}

var NodePersonalPlanCollaborators = planning.NodePersonalPlanCollaborators
