package planningcontract

import (
	"context"
	"database/sql"
	"time"
)

// DateRuleBindingsWriter executes transaction-bound peer-project locking and
// persistence for project_cross_project_date_rule_bindings owned by the
// planning domain inside the caller's *sql.Tx.
type DateRuleBindingsWriter interface {
	LockPeerProjects(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, bindings []CrossProjectDateRuleBinding) error
	PersistBindings(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, revision int64, bindings []CrossProjectDateRuleBinding) error
	VerifyEndpoint(ctx context.Context, tx *sql.Tx, actor Actor, endpoint CrossProjectPlanEndpoint, write bool) (DateRuleBindingVersion, error)
}

// PlanAccessContext carries already-authorized caller access flags into
// transaction-bound planning core read/write contracts used by Phase 2/3 code.
type PlanAccessContext struct {
	Actor         Actor
	ProjectID     string
	Admin         bool
	ProjectEditor bool
	Writing       bool
}

// PlanRowCore carries the non-configmodel fields of a plan tree row shared
// between domain/planning and transitional Phase 2/3 draft/schedule paths in store.
type PlanRowCore struct {
	ID                          string
	ParentID                    string
	RecordID                    string
	RecordRevision              int64
	WorkItemRevision            WorkItemRevision
	ActivityRevision            PlanActivityRevision
	NodeID                      string
	MilestoneID                 string
	IsMilestone                 bool
	Kind                        string
	Title                       string
	Status                      string
	StatusName                  string
	StatusCategory              string
	Schedule                    *Schedule
	BaseDurationWorkdays        *int
	PlannedDurationWorkdays     *int
	PredecessorIDs              []string
	TaskDependencies            []TaskDependency
	CanEditTaskDependencies     bool
	ActivityDependencies        []PlanActivityDependency
	CanEditActivityDependencies bool
	CanEditDraftAssignees       bool
	CanCoverTaskDates           bool
	CanEditMilestoneDue         bool
	AssigneeIDs                 []string
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable
	ActualStartAt               *time.Time
	ActualEndAt                 *time.Time
	CriticalPath                *RecordPlanRowCriticalPath
	BaselineSchedule            *Schedule
	ElementsTotal               *int
	ElementsSatisfied           *int
	ElementsBlocking            *int
	NodeScheduleVisible         bool
}

// AutomationCause identifies the automation run that triggered a dependency completion.
type AutomationCause struct {
	ProjectID string
	RunID     string
}

// PlanCoreWriter exposes narrow transaction-bound read and write contracts
// owned by domain/planning for Phase 2/3 draft, cross-project, schedule, and
// workitem-hook paths remaining in legacy store until Phases 2 and 3 complete.
type PlanCoreWriter interface {
	// Transactional writes to planning-owned tables (zero direct SQL writes in store).
	InsertRecordPlanRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, settings RecordPlanSettings) error
	SaveRecordPlanPlannedDurationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, days *int) error
	WriteTaskDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID string, set []TaskDependency, remove []string) error
	WritePlanActivityDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target PlanActivityEndpoint, set []PlanActivityEdge, remove []PlanActivityEndpoint) error
	SaveRecordTaskNodeBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, taskID, dueDate, nodeID string) error
	AppendRecordTaskNodeChangedTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, taskID string, taskRevision int64, before, after string) error
	DeleteRecordPlanBaselinesForRecordTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
	CreateRecordPlanBaselineTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, configRevision int64, rootID, rootTypeID string, rootRevision int64, input CreateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error)
	ApplyCreateRecordTaskTemplateTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, configRevision int64, parentID, templateID string, input CreateTaskTemplateApplyInput) ([]string, error)

	// Transactional reads, revision proofs, and graph/boundary checks owned by domain/planning.
	LoadRecordPlanSettingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includePendingDateRules bool) (RecordPlanSettings, error)
	LoadTaskDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]TaskDependency, error)
	ValidateRecordTaskOwnerNodeTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, parentID string, parentRoleAssignments map[string][]string, nodeID string, requireUpdate bool) error
	CheckTaskTemplateReplayNodeAccessTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, parentID, templateID string, requireUpdate bool) error
	LoadTaskTemplateOwnerNodeWorkflowTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, parentID string) (TaskTemplateOwnerNodeWorkflow, error)
	SelectRecordPlanRowsTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string) ([]PlanRowCore, bool, error)
	ProjectRecordPlanActivitiesTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, rootRevision int64, rootRoleAssignments map[string][]string, settings RecordPlanSettings) ([]PlanRowCore, error)
	ProjectRecordPlanNodeDateAccessTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, rootStatus string, rootRoleAssignments map[string][]string, rows []PlanRowCore) error
	ProjectRecordPlanPlannedDurationsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, rows []PlanRowCore) error
	ProjectRecordPlanTaskEditAccessTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rows []PlanRowCore, lockGroups bool) error
	LoadEffectiveRecordPlanDateRulesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, flowRules []RecordPlanDateRule, override *[]RecordPlanDateRule) ([]RecordPlanDateRule, error)
	PlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, endpoint PlanActivityEndpoint) (PlanActivityRevision, error)
	RequirePlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, endpoint PlanActivityEndpoint, expected PlanActivityRevision) error
	RequirePlanActivityEndpointsTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, endpoints []PlanActivityEndpoint) error
	RequirePlanTaskEndpointsTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, endpoints []string) error
	RequirePlanTaskAncestorsVisibleTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, ids []string) error
	RequirePlanMutationReadScopeTx(ctx context.Context, tx *sql.Tx, actor Actor) error
	CrossProjectPlanDependencyCycleTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target PlanActivityEndpoint, predecessorProjectID string, predecessor PlanActivityEndpoint) (bool, error)
	PlanDependencyCycleProjectedTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target PlanActivityEndpoint, predecessorProjectID string, added []PlanActivityEndpoint, projected []ProjectedPlanDependency) (bool, error)
	ValidatePlanActivityBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID, targetCategory, nodeID string, set []PlanActivityEdge) error
	ValidateTaskDependencyBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetCategory string, set []TaskDependency) error
	RequireTaskDependencyUpdateTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, recordID string) error
	BumpPlanDependencyRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, currentRevision int64) (int64, error)
	RefreshPlanDependencyRevisionAfterDeliverablesTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, currentRevision int64) (int64, error)
	CheckRecordTransitionPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, beforeCategory, afterCategory string, collectCause bool) (AutomationCause, error)
	CheckTaskPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, checkStart, checkFinish, collectCause bool) (AutomationCause, error)
	CheckPlanActivityPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (AutomationCause, error)
	PlanActivityRecordDoneTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) (bool, error)
	RecordHasPlanNodeDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error)
	ListCompletedTaskPlanNodeWakeOwnersTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, completedTaskIDs []string) ([]string, error)
	LoadTaskTemplatesRawTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64) ([]byte, error)
	VisibleTaskTemplateTypeIDsTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext) (map[string]bool, error)

	// Phase 2 transitional seams for remaining Phase 3 schedule, create-date-rule,
	// and workitem-hook paths (all removed in Phase 3).
	RecordPlanDraftPermissionsTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, recordJSON, nodeFlowJSON []byte) (canEdit, canPublish bool, err error)
	RequireRecordPlanLivePublicationTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, recordJSON, nodeFlowJSON []byte) error
	RequireRecordSchedulePublicationTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, recordJSON []byte) error
	RequireDeliverableFieldPublicationTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, configRevision int64, recordJSON []byte, fields []string) error
	RequireDeliverableLinkPublicationTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, configRevision int64, relationID, sourceID, targetID string) error
	GenerateRecordPlanDeliverablesAtEpochTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, source DeliverableSourcePayload, epoch int64) error
	ValidatePlanDeliverableGenerationTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, source DeliverableSourcePayload, remaining *int, automation bool) error
	PrepareAddReviewElementDeliverableTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, sourceJSON []byte, flowConfigRevision, workflowEpoch int64, nodeJSON []byte, elementKey string) (func(context.Context) (string, error), error)
	RecoverTrimmedRecordReviewElementTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, deliverableID string) error
	TrimReviewElementDeliverableBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) error
	CheckPlanDeliverablesCompletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID, nodeID string, taskDeliverablesJSON []byte, plannedCategories map[string]string, collectCause bool) (AutomationCause, error)
	CheckTaskPlanDeliverablesCompletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID, typeID string, plannedCategories map[string]string, collectCause bool) (AutomationCause, error)
	RequireCrossProjectPlanEndpointTx(ctx context.Context, tx *sql.Tx, access PlanAccessContext, rootID string, endpoint PlanActivityEndpoint) error
	RequireCrossProjectMilestoneRuleDateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, endpoint PlanActivityEndpoint, date string) error
	BindCrossProjectDateRulePresets(seed CrossProjectPlanReference, nodeFlowJSON []byte, bindings []RecordPlanCrossProjectDateRulePresetBinding) ([]CrossProjectPlanDateRule, error)
	StageCrossProjectDateRulePresetsTx(ctx context.Context, tx *sql.Tx, tenantID string, rules []CrossProjectPlanDateRule) ([]StagedCrossProjectDateRuleChange, error)
	AppendCrossProjectPlanDateRuleEventTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, recordID string, recordRevision int64, input UpdateCrossProjectPlanDateRuleInput, operation string, offset int) error
	MarkRecordCreateDateRulesPendingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
}

// Writer bundles transaction-bound planning write/read contracts injected into
// legacy Store via store.WithPlanningWriter during Wave B-3 Batch 9.
type Writer struct {
	DateRuleBindings DateRuleBindingsWriter
	PlanCore         PlanCoreWriter
}

func (writer Writer) empty() bool {
	return writer.DateRuleBindings == nil && writer.PlanCore == nil
}

type writerKey struct{}

// WithWriter attaches writer to ctx for transaction-bound planning operations.
func WithWriter(ctx context.Context, writer Writer) context.Context {
	if writer.empty() {
		return ctx
	}
	return context.WithValue(ctx, writerKey{}, writer)
}

// WriterFrom returns the planning writer attached to ctx, if any.
func WriterFrom(ctx context.Context) Writer {
	writer, _ := ctx.Value(writerKey{}).(Writer)
	return writer
}
