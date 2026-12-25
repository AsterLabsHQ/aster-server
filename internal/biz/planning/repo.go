package planning

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

// CrossProjectPlanRepo defines operations for cross-project plan
// dependency, date-rule, preset, and pending-rule routes.
type CrossProjectPlanRepo interface {
	ListCrossProjectPlanDependencies(ctx context.Context, actor planningmodel.Actor, projectID, rootID string, input CrossProjectPlanDependencyQuery) (CrossProjectPlanDependencyPage, error)
	UpdateCrossProjectPlanDependency(ctx context.Context, actor planningmodel.Actor, projectID, rootID string, input UpdateCrossProjectPlanDependencyInput) (RecordPlanActivityDependencyResult, error)
	ListCrossProjectPlanDateRules(ctx context.Context, actor planningmodel.Actor, projectID, rootID string, input CrossProjectPlanDateRuleQuery) (CrossProjectPlanDateRulePage, error)
	UpdateCrossProjectPlanDateRule(ctx context.Context, actor planningmodel.Actor, projectID, rootID string, input UpdateCrossProjectPlanDateRuleInput) (RecordPlanActivityDependencyResult, error)
	ApplyRecordPlanCrossProjectDateRulePresets(ctx context.Context, actor planningmodel.Actor, projectID, rootID string, input ApplyRecordPlanCrossProjectDateRulePresetsInput) (RecordPlanCrossProjectDateRulePresetsResult, error)
	ApplyRecordPlanPendingDateRules(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, revision PendingDateRuleRevision) error
}

// HolidayCalendarRepo defines operations for planning
// holiday calendar HTTP handlers.
type HolidayCalendarRepo interface {
	ListHolidayCalendars(ctx context.Context, subject authz.Subject) ([]HolidayCalendarSummary, error)
	HolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int) (HolidayCalendar, error)
	ReplaceHolidayCalendar(ctx context.Context, session CalendarSession, region string, year int, input ReplaceHolidayCalendarInput) (HolidayCalendar, error)
	DeleteHolidayCalendar(ctx context.Context, session CalendarSession, region string, year int) error
}

// WorkCalendarRepo defines operations for tenant work calendar and member work time routes.
type WorkCalendarRepo interface {
	TenantWorkCalendar(ctx context.Context, subject authz.Subject) (TenantWorkCalendar, error)
	UpdateTenantWorkCalendar(ctx context.Context, subject authz.Subject, requestID string, input TenantWorkCalendar) (TenantWorkCalendar, error)
	PreviewTenantWorkCalendar(ctx context.Context, subject authz.Subject, input WorkCalendarPreviewInput) (WorkCalendarPreview, error)
	MemberWorkTime(ctx context.Context, subject authz.Subject, memberID string) (MemberWorkTime, error)
	ReplaceMemberWorkTime(ctx context.Context, subject authz.Subject, memberID string, input ReplaceMemberWorkTimeInput) (MemberWorkTime, error)
}

// PlanningTeamRepo defines operations for tenant planning team routes.
type PlanningTeamRepo interface {
	PlanningTeams(ctx context.Context, subject authz.Subject, spaceID string) ([]PlanningTeamSummary, error)
	PlanningTeam(ctx context.Context, subject authz.Subject, teamID string) (PlanningTeam, error)
	CreatePlanningTeam(ctx context.Context, subject authz.Subject, requestID string, input CreatePlanningTeamInput) (PlanningTeam, error)
	UpdatePlanningTeam(ctx context.Context, subject authz.Subject, requestID, teamID string, input UpdatePlanningTeamInput) (PlanningTeam, error)
}

// WorkTimeRepo defines operations for personal and work-item work-time routes.
type WorkTimeRepo interface {
	MyWorkTime(ctx context.Context, subject authz.Subject, input WorkTimeEntryListInput) (MyWorkTimeOverview, error)
	ListWorkTimeEntries(ctx context.Context, subject authz.Subject, projectID, recordID string, input WorkTimeEntryListInput) (WorkTimeEntryPage, error)
	WorkTimeSummary(ctx context.Context, subject authz.Subject, projectID, recordID string, input WorkTimeSummaryInput) (WorkTimeSummary, error)
	CreateWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID string, input CreateWorkTimeEntryInput, idempotencyKey string) (WorkTimeEntry, error)
	UpdateWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, input UpdateWorkTimeEntryInput) (WorkTimeEntry, error)
	VoidWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64) (WorkTimeEntry, error)
}

// DateRuleBindingsRepo defines operations for project cross-project
// date-rule default binding routes.
type DateRuleBindingsRepo interface {
	ProjectCrossProjectDateRuleBindings(ctx context.Context, actor planningmodel.Actor, projectID string) (planningmodel.ProjectCrossProjectDateRuleBindings, error)
	ReplaceProjectCrossProjectDateRuleBindings(ctx context.Context, actor planningmodel.Actor, projectID string, input planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput) (planningmodel.ProjectCrossProjectDateRuleBindings, error)
}

// PersonalPlanRepo defines operations for work-item node personal
// plan routes.
type PersonalPlanRepo interface {
	GetRecordNodePersonalPlan(ctx context.Context, actor planningmodel.Actor, projectID, recordID, nodeID string) (planningmodel.RecordNodePersonalPlan, error)
	UpdateRecordNodePersonalPlan(ctx context.Context, actor planningmodel.Actor, projectID, recordID, nodeID string, input planningmodel.UpdateRecordNodePersonalPlanInput) (planningmodel.RecordNodePersonalPlan, error)
}

// TaskTemplatesRepo defines operations for task-template catalog,
// schedule preview, and instantiation routes.
type TaskTemplatesRepo interface {
	TaskTemplateCatalog(ctx context.Context, actor planningmodel.Actor, projectID string) (TaskTemplateCatalog, error)
	PreviewTaskTemplateSchedule(ctx context.Context, actor planningmodel.Actor, projectID, recordID, templateID string, input TaskTemplateScheduleInput) (TaskTemplateSchedulePreview, error)
	ApplyTaskTemplate(ctx context.Context, actor planningmodel.Actor, projectID, recordID, templateID string, input ApplyTaskTemplateInput) (ApplyTaskTemplateResult, error)
}

// NodeTasksRepo defines operations for node task listing and
// task-to-node binding routes.
type NodeTasksRepo interface {
	ListRecordNodeTasks(ctx context.Context, actor planningmodel.Actor, projectID, recordID, nodeID string) (RecordNodeTasks, error)
	GetRecordTaskNodeBinding(ctx context.Context, actor planningmodel.Actor, projectID, recordID, taskID string) (RecordTaskNodeBinding, error)
	SetRecordTaskNode(ctx context.Context, actor planningmodel.Actor, projectID, recordID, taskID string, input SetRecordTaskNodeInput) (RecordTaskNodeBinding, error)
}

// RecordPlanRepo defines operations for plan tree reads, settings,
// activity revisions, dependencies, and date rules.
type RecordPlanRepo interface {
	RecordPlan(ctx context.Context, actor planningmodel.Actor, projectID, recordID string) (RecordPlan, error)
	RecordPlanWithOptions(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, options RecordPlanOptions) (RecordPlan, error)
	RecordPlanActivityRevision(ctx context.Context, actor planningmodel.Actor, projectID, rootID, activityID string) (RecordPlanActivityRevisionResult, error)
	UpdateRecordPlan(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input UpdateRecordPlanInput) (RecordPlanSettings, error)
	UpdateRecordPlanTaskDependencies(ctx context.Context, actor planningmodel.Actor, projectID, rootID, taskID string, input UpdateRecordPlanTaskDependenciesInput) (RecordPlanTaskDependencyResult, error)
	UpdateRecordPlanActivityDependencies(ctx context.Context, actor planningmodel.Actor, projectID, rootID string, input UpdateRecordPlanActivityDependenciesInput) (RecordPlanActivityDependencyResult, error)
	UpdateRecordPlanDateRules(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input UpdateRecordPlanDateRulesInput) (UpdateRecordPlanDateRulesResult, error)
}

// PlanBaselinesRepo defines operations for plan baseline CRUD,
// batch creation, and comparison routes.
type PlanBaselinesRepo interface {
	ListRecordPlanBaselines(ctx context.Context, actor planningmodel.Actor, projectID, recordID string) (RecordPlanBaselineList, error)
	RecordPlanBaseline(ctx context.Context, actor planningmodel.Actor, projectID, recordID, baselineID string) (RecordPlanBaseline, error)
	CreateRecordPlanBaseline(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input CreateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error)
	UpdateRecordPlanBaseline(ctx context.Context, actor planningmodel.Actor, projectID, recordID, baselineID string, input UpdateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error)
	DeleteRecordPlanBaseline(ctx context.Context, actor planningmodel.Actor, projectID, recordID, baselineID string) error
	BatchCreateRecordPlanBaselines(ctx context.Context, actor planningmodel.Actor, projectID string, input BatchCreateRecordPlanBaselinesInput) (BatchCreateRecordPlanBaselinesResult, error)
	CompareRecordPlanBaselines(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input CompareRecordPlanBaselinesInput) (RecordPlanBaselineCompareResult, error)
}

// RepositoryOperations are implemented directly by the planning repository.
type RepositoryOperations interface {
	HolidayCalendarRepo
	WorkCalendarRepo
	PlanningTeamRepo
	WorkTimeRepo
	DateRuleBindingsRepo
	PersonalPlanRepo
	TaskTemplatesRepo
	NodeTasksRepo
	RecordPlanRepo
	PlanBaselinesRepo
	DraftRepo
	CrossProjectPlanRepo
	ScheduleRepo
}

// DraftRepo defines operations for shared plan draft routes.
type DraftRepo interface {
	RecordPlanDraft(ctx context.Context, actor planningmodel.Actor, projectID, recordID string) (RecordPlanDraft, error)
	SaveRecordPlanDraft(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input SaveRecordPlanDraftInput) (RecordPlanDraft, error)
	ResetRecordPlanDraft(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input ResetRecordPlanDraftInput) (RecordPlanDraft, error)
	PreviewRecordPlanDraft(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input PreviewRecordPlanDraftInput) (RecordPlanDraftPreview, error)
}

// RecordPlanDraftOperations adds publication to the draft operations.
type RecordPlanDraftOperations interface {
	DraftRepo
	PublishRecordPlanDraft(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input PublishRecordPlanDraftInput) (RecordPlanDraftPublishResult, error)
}

// ScheduleRepo defines operations for single-project and
// cross-project smart scheduling, scope discovery, and undo routes.
type ScheduleRepo interface {
	DiscoverRecordPlanScheduleScope(ctx context.Context, actor planningmodel.Actor, projectID, recordID string) (RecordPlanScheduleScope, error)
	PreviewRecordPlanSchedule(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input RecordPlanScheduleInput) (RecordPlanSchedulePreview, error)
	ApplyRecordPlanSchedule(ctx context.Context, actor planningmodel.Actor, projectID, recordID string, input ApplyRecordPlanScheduleInput) (RecordPlanScheduleApplyResult, error)
	UndoRecordPlanSchedule(ctx context.Context, actor planningmodel.Actor, projectID, recordID, applicationID string) (RecordPlanScheduleApplyResult, error)
	PreviewCrossProjectPlanSchedule(ctx context.Context, actor planningmodel.Actor, input CrossProjectPlanScheduleInput) (CrossProjectPlanSchedulePreview, error)
	UndoCrossProjectPlanSchedule(ctx context.Context, actor planningmodel.Actor, applicationID string) (CrossProjectPlanScheduleApplyResult, error)
}

// RecordPlanScheduleOperations includes application of a verified cross-project schedule.
type RecordPlanScheduleOperations interface {
	ScheduleRepo
	ApplyCrossProjectPlanSchedule(ctx context.Context, actor planningmodel.Actor, input ApplyCrossProjectPlanScheduleInput) (CrossProjectPlanScheduleApplyResult, error)
}

// Operations is the application boundary consumed by planning adapters.
type Operations interface {
	RepositoryOperations
	RecordPlanDraftOperations
	RecordPlanScheduleOperations
}

// Repo supplies planning reads, writes, and exclusive scheduling scopes.
type Repo interface {
	RepositoryOperations
	SchedulingRepo
}
