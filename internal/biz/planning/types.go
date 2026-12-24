package planning

import (
	"encoding/json"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// Planning operations use the same value types as collaborating contexts.
type (
	Actor                                           = planningmodel.Actor
	WorkItemRevision                                = planningmodel.WorkItemRevision
	Schedule                                        = planningmodel.Schedule
	PlanActivityRevision                            = planningmodel.PlanActivityRevision
	PendingDateRuleRevision                         = planningmodel.PendingDateRuleRevision
	RecordPlanPendingDateRules                      = planningmodel.RecordPlanPendingDateRules
	TaskDependency                                  = planningmodel.TaskDependency
	PlanActivityDependency                          = planningmodel.PlanActivityDependency
	RecordPlanSettings                              = planningmodel.RecordPlanSettings
	RecordPlanSettingsView                          = planningmodel.RecordPlanSettingsView
	RecordPlanDateRule                              = planningmodel.RecordPlanDateRule
	RecordPlanPlannedDuration                       = planningmodel.RecordPlanPlannedDuration
	RecordPlanOptions                               = planningmodel.RecordPlanOptions
	RecordPlanCriticalPath                          = planningmodel.RecordPlanCriticalPath
	RecordPlanRowCriticalPath                       = planningmodel.RecordPlanRowCriticalPath
	RecordPlanGeneratedDeliverable                  = planningmodel.RecordPlanGeneratedDeliverable
	RecordPlanActivityRevisionResult                = planningmodel.RecordPlanActivityRevisionResult
	UpdateRecordPlanInput                           = planningmodel.UpdateRecordPlanInput
	UpdateRecordPlanTaskDependenciesInput           = planningmodel.UpdateRecordPlanTaskDependenciesInput
	RecordPlanTaskDependencyResult                  = planningmodel.RecordPlanTaskDependencyResult
	UpdateRecordPlanActivityDependenciesInput       = planningmodel.UpdateRecordPlanActivityDependenciesInput
	RecordPlanActivityDependencyResult              = planningmodel.RecordPlanActivityDependencyResult
	UpdateRecordPlanDateRulesInput                  = planningmodel.UpdateRecordPlanDateRulesInput
	UpdateRecordPlanDateRulesResult                 = planningmodel.UpdateRecordPlanDateRulesResult
	RecordNodeTasks                                 = planningmodel.RecordNodeTasks
	RecordTaskNodeBinding                           = planningmodel.RecordTaskNodeBinding
	SetRecordTaskNodeInput                          = planningmodel.SetRecordTaskNodeInput
	TaskTemplateScheduleInput                       = planningmodel.TaskTemplateScheduleInput
	TaskTemplateSchedulePreview                     = planningmodel.TaskTemplateSchedulePreview
	ApplyTaskTemplateInput                          = planningmodel.CreateTaskTemplateApplyInput
	RecordPlanBaselineSummary                       = planningmodel.RecordPlanBaselineSummary
	RecordPlanBaselineList                          = planningmodel.RecordPlanBaselineList
	RecordPlanBaseline                              = planningmodel.RecordPlanBaseline
	CreateRecordPlanBaselineInput                   = planningmodel.CreateRecordPlanBaselineInput
	UpdateRecordPlanBaselineInput                   = planningmodel.UpdateRecordPlanBaselineInput
	BatchCreateRecordPlanBaselinesInput             = planningmodel.BatchCreateRecordPlanBaselinesInput
	BatchCreateRecordPlanBaselinesResult            = planningmodel.BatchCreateRecordPlanBaselinesResult
	CompareRecordPlanBaselinesInput                 = planningmodel.CompareRecordPlanBaselinesInput
	RecordPlanBaselineCompareResult                 = planningmodel.RecordPlanBaselineCompareResult
	RecordPlanDraftRevision                         = planningmodel.RecordPlanDraftRevision
	RecordPlanDraftDates                            = planningmodel.RecordPlanDraftDates
	RecordPlanDraftEstimate                         = planningmodel.RecordPlanDraftEstimate
	RecordPlanScheduleDuration                      = planningmodel.RecordPlanScheduleDuration
	RecordPlanScheduleInput                         = planningmodel.RecordPlanScheduleInput
	RecordPlanSchedulePreview                       = planningmodel.RecordPlanSchedulePreview
	RecordPlanScheduleApplyResult                   = planningmodel.RecordPlanScheduleApplyResult
	ApplyRecordPlanScheduleInput                    = planningmodel.ApplyRecordPlanScheduleInput
	RecordPlanScheduleScope                         = planningmodel.RecordPlanScheduleScope
	CrossProjectPlanScheduleInput                   = planningmodel.CrossProjectPlanScheduleInput
	CrossProjectPlanSchedulePreview                 = planningmodel.CrossProjectPlanSchedulePreview
	ApplyCrossProjectPlanScheduleInput              = planningmodel.ApplyCrossProjectPlanScheduleInput
	CrossProjectPlanScheduleApplyResult             = planningmodel.CrossProjectPlanScheduleApplyResult
	CrossProjectPlanDependencyQuery                 = planningmodel.CrossProjectPlanDependencyQuery
	CrossProjectPlanDependencyPage                  = planningmodel.CrossProjectPlanDependencyPage
	UpdateCrossProjectPlanDependencyInput           = planningmodel.UpdateCrossProjectPlanDependencyInput
	CrossProjectPlanDateRuleQuery                   = planningmodel.CrossProjectPlanDateRuleQuery
	CrossProjectPlanDateRulePage                    = planningmodel.CrossProjectPlanDateRulePage
	UpdateCrossProjectPlanDateRuleInput             = planningmodel.UpdateCrossProjectPlanDateRuleInput
	ApplyRecordPlanCrossProjectDateRulePresetsInput = planningmodel.ApplyRecordPlanCrossProjectDateRulePresetsInput
	RecordPlanCrossProjectDateRulePresetsResult     = planningmodel.RecordPlanCrossProjectDateRulePresetsResult
)

// RecordPlan holds the projected plan tree, settings, critical path, and metadata for one work item.
type RecordPlan struct {
	RecordID                     string                                          `json:"recordId"`
	RecordRevision               int64                                           `json:"-"`
	WorkItemRevision             WorkItemRevision                                `json:"recordRevision"`
	CanEdit                      bool                                            `json:"canEdit"`
	CanPublishDirect             *bool                                           `json:"canPublishDirect,omitempty"`
	Settings                     RecordPlanSettingsView                          `json:"settings"`
	Rows                         []RecordPlanRow                                 `json:"rows"`
	Truncated                    bool                                            `json:"truncated,omitempty"`
	DateRules                    []RecordPlanDateRule                            `json:"dateRules,omitempty"`
	DateRulesOverridden          bool                                            `json:"dateRulesOverridden,omitempty"`
	CrossProjectDateRulePresets  []configmodel.ProjectCrossProjectDateRulePreset `json:"crossProjectDateRulePresets,omitempty"`
	PendingCrossProjectDateRules *RecordPlanPendingDateRules                     `json:"pendingCrossProjectDateRules,omitempty"`
	CriticalPath                 *RecordPlanCriticalPath                         `json:"criticalPath,omitempty"`
	Baseline                     *RecordPlanBaselineSummary                      `json:"baseline,omitempty"`
	BaselinePartial              bool                                            `json:"baselinePartial,omitempty"`
}

// RecordPlanRow represents one work-item or workflow-node row in a projected plan tree.
type RecordPlanRow struct {
	ID                          string                           `json:"id"`
	ParentID                    string                           `json:"parentId,omitempty"`
	RecordID                    string                           `json:"recordId"`
	RecordRevision              int64                            `json:"-"`
	WorkItemRevision            WorkItemRevision                 `json:"recordRevision,omitempty"`
	ActivityRevision            PlanActivityRevision             `json:"activityRevision,omitempty"`
	ScheduleRevision            planningmodel.ScheduleRevision   `json:"scheduleRevision,omitempty"`
	NodeID                      string                           `json:"nodeId,omitempty"`
	MilestoneID                 string                           `json:"milestoneId,omitempty"`
	IsMilestone                 bool                             `json:"isMilestone,omitempty"`
	Kind                        string                           `json:"kind"`
	Title                       string                           `json:"title"`
	Status                      string                           `json:"status,omitempty"`
	StatusName                  string                           `json:"statusName,omitempty"`
	StatusCategory              string                           `json:"statusCategory,omitempty"`
	StatusColor                 string                           `json:"statusColor,omitempty"`
	Schedule                    *Schedule                        `json:"schedule,omitempty"`
	BaseDurationWorkdays        *int                             `json:"baseDurationWorkdays,omitempty"`
	PlannedDurationWorkdays     *int                             `json:"plannedDurationWorkdays,omitempty"`
	PredecessorIDs              []string                         `json:"predecessorIds,omitempty"`
	TaskDependencies            []TaskDependency                 `json:"taskDependencies,omitempty"`
	CanEditTaskDependencies     bool                             `json:"canEditTaskDependencies,omitempty"`
	ActivityDependencies        []PlanActivityDependency         `json:"activityDependencies,omitempty"`
	CanEditActivityDependencies bool                             `json:"canEditActivityDependencies,omitempty"`
	CanEditDraftAssignees       bool                             `json:"canEditDraftAssignees,omitempty"`
	CanCoverTaskDates           bool                             `json:"canCoverTaskDates,omitempty"`
	CanEditMilestoneDue         bool                             `json:"canEditMilestoneDue,omitempty"`
	AssigneeIDs                 []string                         `json:"assigneeIds,omitempty"`
	PlanDeliverables            *RecordPlanDeliverableOptions    `json:"planDeliverables,omitempty"`
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable `json:"generatedDeliverables,omitempty"`
	ActualStartAt               *time.Time                       `json:"actualStartAt,omitempty"`
	ActualEndAt                 *time.Time                       `json:"actualEndAt,omitempty"`
	CriticalPath                *RecordPlanRowCriticalPath       `json:"criticalPath,omitempty"`
	BaselineSchedule            *Schedule                        `json:"baselineSchedule,omitempty"`
	ElementsTotal               *int                             `json:"elementsTotal,omitempty"`
	ElementsSatisfied           *int                             `json:"elementsSatisfied,omitempty"`
	NodeScheduleVisible         bool                             `json:"-"`
	ElementsBlocking            *int                             `json:"elementsBlocking,omitempty"`
}

// RecordPlanDeliverableOptions describes configured deliverable fields and relations on a plan row.
type RecordPlanDeliverableOptions struct {
	Fields    []RecordPlanDeliverableField    `json:"fields,omitempty"`
	Relations []RecordPlanDeliverableRelation `json:"relations,omitempty"`
}

// RecordPlanDeliverableField describes one deliverable field option on a plan row.
type RecordPlanDeliverableField struct {
	configmodel.Field
	Value   json.RawMessage `json:"value,omitempty"`
	CanEdit bool            `json:"canEdit"`
}

// RecordPlanDeliverableRelation describes one deliverable relation port on a plan row.
type RecordPlanDeliverableRelation struct {
	configmodel.ProjectPlanDeliverableRelation
	Name         string                               `json:"name"`
	TargetTypeID string                               `json:"targetTypeId"`
	Targets      []crossspacemodel.RecordLinkEndpoint `json:"targets"`
	CanEdit      bool                                 `json:"canEdit"`
}

// TaskTemplateCatalog lists visible project task templates at the current config revision.
type TaskTemplateCatalog struct {
	Items                  []configmodel.TaskTemplate `json:"items"`
	ConfigRevision         int64                      `json:"configRevision"`
	UnavailableTemplateIDs []string                   `json:"unavailableTemplateIds,omitempty"`
}

// ApplyTaskTemplateResult reports the applied task template and created tasks.
type ApplyTaskTemplateResult struct {
	Items            []workitemmodel.Record `json:"items"`
	CalendarRevision *int64                 `json:"calendarRevision,omitempty"`
}

func ValidScheduleDate(value string) bool { return validate.ValidScheduleDate(value) }

func Invalid(code, message string) error { return errs.Invalid(code, message) }

func Missing(code, message string) error { return errs.NotFound(code, message) }

func unauthorized(code, message string) error {
	return errs.Unauthorized(code, message)
}

func InvalidApplicationToken() error {
	return unauthorized("invalid_token", "应用访问令牌无效或已过期")
}
