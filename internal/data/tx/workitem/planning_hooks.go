package workitem

import (
	"context"
	"database/sql"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// TaskOnCreateHooks owns tasks and record_node_task_bindings writes during
// work-item creation until planning extracts.
type TaskOnCreateHooks struct {
	ValidateTaskOwnerNode func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, parent workitemmodel.Record, ownerNodeID string, requireExistingParent bool) error
	InsertTask            func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, task workitemmodel.Record, ownerID, ownerNodeID string, baseDurationWorkdays *int) error
	AppendTaskNodeChanged func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, ownerID string, task workitemmodel.Record, previousNodeID, nodeID string) error
}

// ResolvePreset lets planning use the same read snapshot for values and workflow selection.
type ResolvePreset func(ctx context.Context, tx *sql.Tx, revision int64, definition configmodel.ProjectDefinition) (workitemmodel.CreateWorkItemInput, error)

// PendingDateRuleOnCreateHooks owns cross-project date-rule planning and
// pending-rule persistence during work-item creation until planning extracts.
type PendingDateRuleOnCreateHooks struct {
	Plan  func(ctx context.Context, actor workitemmodel.Actor, projectID string, input workitemmodel.CreateWorkItemInput, key string, resolve ResolvePreset) workitemmodel.DateRulePlan
	Apply func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, record workitemmodel.Record, nodeFlow *configmodel.ProjectNodeFlow, plan workitemmodel.DateRulePlan, peersLocked bool) (workitemmodel.Record, error)
}

// CreatedDeliverable pairs the staged record with the persisted planning binding.
type CreatedDeliverable struct {
	Record  workitemmodel.Record
	Binding event.ReviewFacts
}

// PlanDeliverableAndScheduleHooks owns task-template, deliverable generation,
// schedule/milestone publication, predecessor gating, and plan-node wake hooks
// until planning extracts.
type PlanDeliverableAndScheduleHooks struct {
	NormalizeCreateTaskTemplate                  func(actor workitemmodel.Actor, selection *workitemmodel.CreateRecordTaskTemplateInput) (*workitemmodel.CreateRecordTaskTemplateInput, error)
	SelectCreateTaskTemplate                     func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, configRevision int64, parent workitemmodel.Record, selection *workitemmodel.CreateRecordTaskTemplateInput) (workitemmodel.SelectedTaskTemplate, error)
	ApplyCreateTaskTemplate                      func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, configRevision int64, parent workitemmodel.Record, selected workitemmodel.SelectedTaskTemplate, options *workitemmodel.CreateRecordTaskTemplateInput) (*workitemmodel.CreatedTaskTemplateApplication, error)
	CheckTaskTemplateReplayNodeAccess            func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, parentID, templateID string, requireUpdate bool) error
	GenerateDeliverables                         func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource) error
	ValidateAutomationDeliverables               func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource) error
	RequirePlanDeliverablesCompleted             func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitemmodel.Record, nodeID string, taskDeliverables *configmodel.ProjectPlanDeliverables) error
	CheckTaskPlanDeliverablesCompleted           func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, collectCause bool) (workitemmodel.AutomationCause, error)
	CheckRecordTransitionPredecessors            func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, targetStatus string, collectCause bool) (workitemmodel.AutomationCause, error)
	RecoverTrimmedReviewElement                  func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, deliverableID string) error
	WakePlanNodeStartsForCompletedTask           func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, before, after workitemmodel.Record, collectCause, internal bool) error
	WakePlanNodeStarts                           func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, completedTaskIDs []string) ([]string, error)
	CheckTaskPredecessors                        func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, checkStart, checkFinish, collectCause bool) (workitemmodel.AutomationCause, error)
	CheckPlanActivityPredecessors                func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool) (workitemmodel.AutomationCause, error)
	CheckPlanActivityPredecessorsWithLocalNodes  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (workitemmodel.AutomationCause, error)
	LoadTaskDependencies                         func(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]workitemmodel.TaskDependencyEdge, error)
	CheckPlanDeliverablesCompleted               func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitemmodel.Record, nodeID string, taskDeliverables *configmodel.ProjectPlanDeliverables, collectCause bool) (workitemmodel.AutomationCause, error)
	RequireTaskPlanDeliverablesCompletedStatuses func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, plannedCategories map[string]string) error
	ValidatePlanDeliverableGeneration            func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource, remaining *int, checkAudience bool) error
	GenerateDeliverablesAtEpoch                  func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource, epoch int64) error
	RecordHasPlanNodeDependencies                func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error)
	AdvanceRecordNodeStartsWithCauses            func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, graph workitemmodel.RecordNodeGraph, state *workitemmodel.RecordNodeState, current map[string]int, now time.Time, collectCause bool) error
	RecordPlanDraftPermissions                   func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, projectEditor, writing bool, record workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot) (canEditDraft, canPublish bool, err error)
	HasVisibleRecordPlan                         func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin bool, configRevision int64, record workitemmodel.Record) (bool, error)
	RequireRecordPlanLivePublication             func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, projectEditor, writing bool, record workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot) error
	TrimReviewElementDeliverableBinding          func(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) (event.ReviewFacts, error)
	PrepareAddReviewElementDeliverable           func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.Record, flowConfigRevision, workflowEpoch int64, node configmodel.ProjectWorkflowNode, elementKey string) (func(context.Context) (CreatedDeliverable, error), error)
	ApplyCrossSpaceNodeSchedule                  func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, record workitemmodel.Record, nodeID string, expectedPlanRevision int64, schedule *workitemmodel.Schedule, audit CrossSpaceEventAudit) error
}

// TransitionGateReader prepares read-only predecessor and deliverable checks for a set of records.
type TransitionGateReader func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids []string,
	flows map[string]workitemmodel.RecordFlowSnapshot) (PlanDeliverableAndScheduleHooks, error)

// PublicationSelection borrows the records and their pinned workflows from
// the work item transaction. Planning resolves their parent and date limits.
type PublicationSelection struct {
	Records    map[string]workitemmodel.Record
	Flows      map[string]workitemmodel.RecordFlowSnapshot
	Definition configmodel.ProjectDefinition
}

type PublicationChecks interface {
	RequireFields(context.Context, int64, workitemmodel.Record, []string) error
	RequireSchedule(context.Context, workitemmodel.Record) error
	ValidateDue(context.Context, workitemmodel.Record, string) error
	RequireLink(context.Context, int64, workitemmodel.Link) error
}

// PlanningHooks binds planning operations used by the work item service.
type PlanningHooks struct {
	Publications                  func(context.Context, *sql.Tx, workitemmodel.Actor, string, bool, bool, *PublicationSelection) (PublicationChecks, error)
	ReadTransitionGates           TransitionGateReader
	InsertTaskOnCreate            TaskOnCreateHooks
	RecordPendingDateRuleOnCreate PendingDateRuleOnCreateHooks
	InsertNodePresetDependencies  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, flow configmodel.ProjectNodeFlow) error
	CleanupDeletedRecordPlanData  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
	PlanDeliverableAndSchedule    PlanDeliverableAndScheduleHooks
}
