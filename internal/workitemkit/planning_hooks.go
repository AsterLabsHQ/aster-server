package workitemkit

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
)

// TaskDependencyEdge describes one predecessor edge read from task_dependencies.
type TaskDependencyEdge struct {
	PredecessorID string
	Kind          string
}

// AutomationCause carries optional automation causation coordinates across L2
// without coupling workitemkit to automationkit.
type AutomationCause struct {
	ProjectID string
	RunID     string
}

// DateRulePlan holds the pre-transaction cross-project date-rule plan for
// work-item creation.
type DateRulePlan interface {
	ProjectIDs() []string
}

// SelectedTaskTemplate describes a matched create-time task template.
type SelectedTaskTemplate struct {
	Template         any
	HoldsInitialNode bool
	SelectorFieldID  string
}

// DeliverableSource carries the record creation facts needed to generate or
// validate configured plan deliverables.
type DeliverableSource struct {
	Record            Record
	IsTask            bool
	ConfigRevision    int64
	NodeFlow          *configmodel.ProjectNodeFlow
	TaskDeliverables  *configmodel.ProjectPlanDeliverables
	DeliverableBudget *int
}

// TaskOnCreateHooks owns tasks and record_node_task_bindings writes during
// work-item creation until planning extracts.
type TaskOnCreateHooks struct {
	ValidateTaskOwnerNode func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, parent Record, ownerNodeID string, requireExistingParent bool) error
	InsertTask            func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, task Record, ownerID, ownerNodeID string, baseDurationWorkdays *int) error
	AppendTaskNodeChanged func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, ownerID string, task Record, previousNodeID, nodeID string) error
}

// PendingDateRuleOnCreateHooks owns cross-project date-rule planning and
// pending-rule persistence during work-item creation until planning extracts.
type PendingDateRuleOnCreateHooks struct {
	Plan              func(ctx context.Context, actor Actor, projectID string, input CreateWorkItemInput, key string) DateRulePlan
	LockMemberAccount func(ctx context.Context, tx *sql.Tx, actor Actor) error
	Apply             func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, record Record, nodeFlow *configmodel.ProjectNodeFlow, plan DateRulePlan, peersLocked bool) (Record, error)
}

// PlanDeliverableAndScheduleHooks owns task-template, deliverable generation,
// schedule/milestone publication, predecessor gating, and plan-node wake hooks
// until planning extracts.
type PlanDeliverableAndScheduleHooks struct {
	NormalizeCreateTaskTemplate                  func(actor Actor, selection *CreateRecordTaskTemplateInput) (*CreateRecordTaskTemplateInput, error)
	SelectCreateTaskTemplate                     func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, configRevision int64, parent Record, selection *CreateRecordTaskTemplateInput) (SelectedTaskTemplate, error)
	ApplyCreateTaskTemplate                      func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, configRevision int64, parent Record, selected SelectedTaskTemplate, options *CreateRecordTaskTemplateInput) (*CreatedTaskTemplateApplication, error)
	CheckTaskTemplateReplayNodeAccess            func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, parentID, templateID string, requireUpdate bool) error
	GenerateDeliverables                         func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, source DeliverableSource) error
	ValidateAutomationDeliverables               func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, source DeliverableSource) error
	RequirePlanDeliverablesCompleted             func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, nodeID string, taskDeliverables *configmodel.ProjectPlanDeliverables) error
	CheckTaskPlanDeliverablesCompleted           func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before Record, collectCause bool) (AutomationCause, error)
	RequireDeliverableFieldPublication           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, configRevision int64, before Record, changedIDs []string) error
	RequireRecordSchedulePublication             func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, before Record) error
	ValidateRecordMilestoneTaskDue               func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, before Record, due string) error
	CheckRecordTransitionPredecessors            func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before Record, targetStatus string, collectCause bool) (AutomationCause, error)
	RecoverTrimmedReviewElement                  func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, deliverableID string) error
	WakePlanNodeStartsForCompletedTask           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, before, after Record, collectCause, internal bool) error
	WakePlanNodeStarts                           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, completedTaskIDs []string) ([]string, error)
	CheckTaskPredecessors                        func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before Record, checkStart, checkFinish, collectCause bool) (AutomationCause, error)
	CheckPlanActivityPredecessors                func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool) (AutomationCause, error)
	CheckPlanActivityPredecessorsWithLocalNodes  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (AutomationCause, error)
	LoadTaskDependencies                         func(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]TaskDependencyEdge, error)
	CheckPlanDeliverablesCompleted               func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, nodeID string, taskDeliverables *configmodel.ProjectPlanDeliverables, collectCause bool) (AutomationCause, error)
	RequireTaskPlanDeliverablesCompletedStatuses func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before Record, plannedCategories map[string]string) error
	ValidatePlanDeliverableGeneration            func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, source DeliverableSource, remaining *int, checkAudience bool) error
	GenerateDeliverablesAtEpoch                  func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, source DeliverableSource, epoch int64) error
	RecordHasPlanNodeDependencies                func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error)
	AdvanceRecordNodeStartsWithCauses            func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, graph RecordNodeGraph, state *RecordNodeState, current map[string]int, now time.Time, collectCause bool) error
	RecordPlanDraftPermissions                   func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, projectEditor, writing bool, record Record, flow *RecordFlowSnapshot) (canEditDraft, canPublish bool, err error)
	RequireRecordPlanLivePublication             func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, projectEditor, writing bool, record Record, flow *RecordFlowSnapshot) error
	TrimReviewElementDeliverableBinding          func(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) error
	PrepareAddReviewElementDeliverable           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, admin, writing bool, source Record, flowConfigRevision, workflowEpoch int64, node configmodel.ProjectWorkflowNode, elementKey string) (func(context.Context) (string, error), error)
	ApplyCrossSpaceNodeSchedule                  func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, record Record, nodeID string, expectedPlanRevision int64, schedule *Schedule, audit CrossSpaceEventAudit) error
}

// PlanningHooks groups ONLY the 5 narrow cross-domain write hooks pointing to
// unextracted planning tables (tasks, pending cross-project date rules, node
// preset dependencies, deleted-record plan cleanup, and plan deliverables /
// schedule / task templates).
type PlanningHooks struct {
	InsertTaskOnCreate            TaskOnCreateHooks
	RecordPendingDateRuleOnCreate PendingDateRuleOnCreateHooks
	InsertNodePresetDependencies  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, flow configmodel.ProjectNodeFlow) error
	CleanupDeletedRecordPlanData  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
	PlanDeliverableAndSchedule    PlanDeliverableAndScheduleHooks
}
