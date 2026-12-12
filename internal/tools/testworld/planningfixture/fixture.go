// Package planningfixture connects integration tests to the planning domain.
package planningfixture

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/app/command/planschedule"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
	platformdb "ones.local/backend/internal/platform/db"
)

const (
	NodeScheduleModeNodeTotal    = planningcontract.NodeScheduleModeNodeTotal
	NodeScheduleModePerPerson    = planningcontract.NodeScheduleModePerPerson
	NodeScheduleModeDynamic      = planningcontract.NodeScheduleModeDynamic
	TaskDependencyFinishToStart  = planningcontract.TaskDependencyFinishToStart
	TaskDependencyFinishToFinish = planningcontract.TaskDependencyFinishToFinish
)

type (
	Service                                         = planning.Service
	ServiceOption                                   = planning.ServiceOption
	HolidayCalendarService                          = planning.HolidayCalendarService
	WorkTimeCollaborators                           = planning.WorkTimeCollaborators
	Actor                                           = planningcontract.Actor
	Writer                                          = planningcontract.Writer
	PlanCoreWriter                                  = planningcontract.PlanCoreWriter
	ProjectEventWriter                              = planningcontract.ProjectEventWriter
	ProjectEventWriterFunc                          = planningcontract.ProjectEventWriterFunc
	DateRuleBindingsWriter                          = planningcontract.DateRuleBindingsWriter
	DateRuleBindingsCollaborators                   = planningcontract.DateRuleBindingsCollaborators
	PersonalPlanContext                             = planningcontract.PersonalPlanContext
	PersonalPlanCollaborators                       = planningcontract.PersonalPlanCollaborators
	CrossProjectPlanEndpoint                        = planningcontract.CrossProjectPlanEndpoint
	ProjectCrossProjectDateRuleSlot                 = planningcontract.ProjectCrossProjectDateRuleSlot
	CrossProjectDateRuleBinding                     = planningcontract.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBinding              = planningcontract.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBindings             = planningcontract.ProjectCrossProjectDateRuleBindings
	ReplaceProjectCrossProjectDateRuleBindingsInput = planningcontract.ReplaceProjectCrossProjectDateRuleBindingsInput
	DateRuleBindingVersion                          = planningcontract.DateRuleBindingVersion
	WorkItemRevision                                = planningcontract.WorkItemRevision
	NodePersonalPlanRevision                        = planningcontract.NodePersonalPlanRevision
	Schedule                                        = planningcontract.Schedule
	RecordNodeDynamicPlan                           = planningcontract.RecordNodeDynamicPlan
	RecordNodePersonalPlan                          = planningcontract.RecordNodePersonalPlan
	UpdateRecordNodePersonalPlanInput               = planningcontract.UpdateRecordNodePersonalPlanInput
	HolidayCalendar                                 = planning.HolidayCalendar
	HolidayCalendarDay                              = planning.HolidayCalendarDay
	HolidayCalendarSummary                          = planning.HolidayCalendarSummary
	ReplaceHolidayCalendarInput                     = planning.ReplaceHolidayCalendarInput
	RegionalHolidayEntry                            = planning.RegionalHolidayEntry
	RegionalHolidayLookup                           = planning.RegionalHolidayLookup
	TenantWorkCalendar                              = planning.TenantWorkCalendar
	WorkCalendarRule                                = planning.WorkCalendarRule
	WorkCalendarPreviewInput                        = planning.WorkCalendarPreviewInput
	WorkCalendarDay                                 = planning.WorkCalendarDay
	WorkCalendarPreview                             = planning.WorkCalendarPreview
	PlanningTeamSummary                             = planning.PlanningTeamSummary
	PlanningTeam                                    = planning.PlanningTeam
	CreatePlanningTeamInput                         = planning.CreatePlanningTeamInput
	UpdatePlanningTeamInput                         = planning.UpdatePlanningTeamInput
	WorkTimeEntry                                   = planning.WorkTimeEntry
	CreateWorkTimeEntryInput                        = planning.CreateWorkTimeEntryInput
	UpdateWorkTimeEntryInput                        = planning.UpdateWorkTimeEntryInput
	WorkTimeEntryListInput                          = planning.WorkTimeEntryListInput
	WorkTimeEntryPage                               = planning.WorkTimeEntryPage
	MyWorkTimeOverview                              = planning.MyWorkTimeOverview
	MyWorkTimeDay                                   = planning.MyWorkTimeDay
	MyWorkTimeEntry                                 = planning.MyWorkTimeEntry
	WorkTimeSummaryInput                            = planning.WorkTimeSummaryInput
	WorkTimeSummary                                 = planning.WorkTimeSummary
	WorkTimeSummaryGroup                            = planning.WorkTimeSummaryGroup
	TaskTemplate                                    = configmodel.TaskTemplate
	TaskTemplateItem                                = configmodel.TaskTemplateItem
	TaskTemplateNodeDependency                      = configmodel.TaskTemplateNodeDependency
	TaskTemplateScheduleRule                        = configmodel.TaskTemplateScheduleRule
	TaskTemplateScheduleEndpoint                    = configmodel.TaskTemplateScheduleEndpoint
	TaskTemplateCreateCondition                     = configmodel.TaskTemplateCreateCondition
	TaskTemplateInitialLink                         = configmodel.TaskTemplateInitialLink
	TaskTemplateCatalog                             = planning.TaskTemplateCatalog
	TaskTemplateScheduleInput                       = planning.TaskTemplateScheduleInput
	TaskTemplateScheduleItem                        = planning.TaskTemplateScheduleItem
	TaskTemplateSchedulePreview                     = planning.TaskTemplateSchedulePreview
	TaskTemplateItemAssignments                     = planning.TaskTemplateItemAssignments
	ApplyTaskTemplateInput                          = planning.ApplyTaskTemplateInput
	ApplyTaskTemplateResult                         = planning.ApplyTaskTemplateResult
	RecordTaskNodeBindingRevision                   = planning.RecordTaskNodeBindingRevision
	RecordNodeTask                                  = planning.RecordNodeTask
	RecordNodeTasks                                 = planning.RecordNodeTasks
	SetRecordTaskNodeInput                          = planning.SetRecordTaskNodeInput
	RecordTaskNodeBinding                           = planning.RecordTaskNodeBinding
	PlanSettingsRevision                            = planning.PlanSettingsRevision
	PlanActivityRevision                            = planning.PlanActivityRevision
	TaskDependency                                  = planning.TaskDependency
	PlanActivityDependency                          = planning.PlanActivityDependency
	RecordPlanNodeSchedule                          = planning.RecordPlanNodeSchedule
	RecordPlanMilestone                             = planning.RecordPlanMilestone
	RecordPlanDateRule                              = planning.RecordPlanDateRule
	RecordPlanSettings                              = planning.RecordPlanSettings
	RecordPlanSettingsView                          = planning.RecordPlanSettingsView
	RecordPlanOptions                               = planning.RecordPlanOptions
	RecordPlan                                      = planning.RecordPlan
	RecordPlanRow                                   = planning.RecordPlanRow
	RecordPlanDeliverableOptions                    = planning.RecordPlanDeliverableOptions
	RecordPlanDeliverableField                      = planning.RecordPlanDeliverableField
	RecordPlanDeliverableRelation                   = planning.RecordPlanDeliverableRelation
	RecordPlanGeneratedDeliverable                  = planning.RecordPlanGeneratedDeliverable
	RecordPlanPendingDateRules                      = planning.RecordPlanPendingDateRules
	RecordPlanCriticalPath                          = planning.RecordPlanCriticalPath
	RecordPlanRowCriticalPath                       = planning.RecordPlanRowCriticalPath
	RecordPlanActivityRevisionResult                = planning.RecordPlanActivityRevisionResult
	UpdateRecordPlanInput                           = planning.UpdateRecordPlanInput
	UpdateRecordPlanTaskDependenciesInput           = planning.UpdateRecordPlanTaskDependenciesInput
	RecordPlanTaskDependencyResult                  = planning.RecordPlanTaskDependencyResult
	UpdateRecordPlanActivityDependenciesInput       = planning.UpdateRecordPlanActivityDependenciesInput
	RecordPlanActivityDependencyResult              = planning.RecordPlanActivityDependencyResult
	UpdateRecordPlanDateRulesInput                  = planning.UpdateRecordPlanDateRulesInput
	UpdateRecordPlanDateRulesResult                 = planning.UpdateRecordPlanDateRulesResult
	RecordPlanBaselineSummary                       = planning.RecordPlanBaselineSummary
	RecordPlanBaselineList                          = planning.RecordPlanBaselineList
	RecordPlanBaselineRow                           = planning.RecordPlanBaselineRow
	RecordPlanBaseline                              = planning.RecordPlanBaseline
	CreateRecordPlanBaselineInput                   = planning.CreateRecordPlanBaselineInput
	UpdateRecordPlanBaselineInput                   = planning.UpdateRecordPlanBaselineInput
	BatchCreateRecordPlanBaselinesInput             = planning.BatchCreateRecordPlanBaselinesInput
	BatchCreateRecordPlanBaselinesResult            = planning.BatchCreateRecordPlanBaselinesResult
	CompareRecordPlanBaselinesInput                 = planning.CompareRecordPlanBaselinesInput
	RecordPlanBaselineCompareRow                    = planning.RecordPlanBaselineCompareRow
	RecordPlanBaselineCompareSummary                = planning.RecordPlanBaselineCompareSummary
	RecordPlanBaselineCompareResult                 = planning.RecordPlanBaselineCompareResult
	RecordPlanDraftRevision                         = planning.RecordPlanDraftRevision
	RecordPlanDraftDates                            = planning.RecordPlanDraftDates
	RecordPlanDraftEstimate                         = planning.RecordPlanDraftEstimate
	RecordPlanDraftDeliverableLink                  = planning.RecordPlanDraftDeliverableLink
	RecordPlanDraftDeliverables                     = planning.RecordPlanDraftDeliverables
	RecordPlanDraftEdit                             = planning.RecordPlanDraftEdit
	RecordPlanDraft                                 = planning.RecordPlanDraft
	SaveRecordPlanDraftInput                        = planning.SaveRecordPlanDraftInput
	ResetRecordPlanDraftInput                       = planning.ResetRecordPlanDraftInput
	PreviewRecordPlanDraftInput                     = planning.PreviewRecordPlanDraftInput
	PublishRecordPlanDraftInput                     = planning.PublishRecordPlanDraftInput
	RecordPlanDraftDifference                       = planning.RecordPlanDraftDifference
	RecordPlanDraftPreview                          = planning.RecordPlanDraftPreview
	RecordPlanDraftPublishResult                    = planning.RecordPlanDraftPublishResult
	RecordPlanScheduleChange                        = planning.RecordPlanScheduleChange
	RecordPlanScheduleDuration                      = planning.RecordPlanScheduleDuration
	RecordPlanScheduleInput                         = planning.RecordPlanScheduleInput
	RecordPlanScheduleItem                          = planning.RecordPlanScheduleItem
	RecordPlanSchedulePreview                       = planning.RecordPlanSchedulePreview
	RecordPlanScheduleApplyResult                   = planning.RecordPlanScheduleApplyResult
	ApplyRecordPlanScheduleInput                    = planning.ApplyRecordPlanScheduleInput
	RecordPlanScheduleScope                         = planning.RecordPlanScheduleScope
	RecordPlanScheduleScopePlan                     = planning.RecordPlanScheduleScopePlan
	RecordPlanScheduleScopeActivity                 = planning.RecordPlanScheduleScopeActivity
	CrossProjectPlanReference                       = planning.CrossProjectPlanReference
	CrossProjectPlanScheduleDuration                = planning.CrossProjectPlanScheduleDuration
	CrossProjectPlanScheduleChange                  = planning.CrossProjectPlanScheduleChange
	CrossProjectPlanScheduleInput                   = planning.CrossProjectPlanScheduleInput
	CrossProjectPlanSchedulePreview                 = planning.CrossProjectPlanSchedulePreview
	CrossProjectPlanSchedulePlanPreview             = planning.CrossProjectPlanSchedulePlanPreview
	CrossProjectPlanScheduleItem                    = planning.CrossProjectPlanScheduleItem
	ApplyCrossProjectPlanScheduleInput              = planning.ApplyCrossProjectPlanScheduleInput
	CrossProjectPlanScheduleApplyResult             = planning.CrossProjectPlanScheduleApplyResult
	CrossProjectPlanSchedulePlanResult              = planning.CrossProjectPlanSchedulePlanResult
	RecordPlanPlannedDuration                       = planning.RecordPlanPlannedDuration
	CrossProjectPlanDependency                      = planning.CrossProjectPlanDependency
	CrossProjectPlanDependencyQuery                 = planning.CrossProjectPlanDependencyQuery
	CrossProjectPlanDependencyPage                  = planning.CrossProjectPlanDependencyPage
	UpdateCrossProjectPlanDependencyInput           = planning.UpdateCrossProjectPlanDependencyInput
	CrossProjectPlanDateRule                        = planning.CrossProjectPlanDateRule
	CrossProjectPlanDateRuleQuery                   = planning.CrossProjectPlanDateRuleQuery
	CrossProjectPlanDateRulePage                    = planning.CrossProjectPlanDateRulePage
	UpdateCrossProjectPlanDateRuleInput             = planning.UpdateCrossProjectPlanDateRuleInput
	RecordPlanCrossProjectDateRulePresetBinding     = planning.RecordPlanCrossProjectDateRulePresetBinding
	ApplyRecordPlanCrossProjectDateRulePresetsInput = planning.ApplyRecordPlanCrossProjectDateRulePresetsInput
	RecordPlanCrossProjectDateRulePresetsResult     = planning.RecordPlanCrossProjectDateRulePresetsResult
	PendingDateRuleRevision                         = planning.PendingDateRuleRevision
	Record                                          = workitemcontract.Record
)

func New(conn *sql.DB, collaborators WorkTimeCollaborators, opts ...ServiceOption) *Service {
	options := append([]ServiceOption{planning.WithAutomationWriter(automation.Writer())}, opts...)
	return planning.NewService(platformdb.NewTxManager(conn), collaborators, options...)
}

func WithWorkItemWriter(writer workitemcontract.Writer) ServiceOption {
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
	return planning.NormalizeTenantWorkCalendar(input)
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
func ScheduleCommands(conn *sql.DB, svc *Service) *planschedule.Commands {
	return planschedule.New(platformdb.NewTxManager(conn), svc)
}

var NodePersonalPlanCollaborators = planning.NodePersonalPlanCollaborators
