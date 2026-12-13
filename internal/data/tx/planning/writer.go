package planning

import (
	"context"
	"database/sql"

	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

// DateRuleBindingsWriter executes transaction-bound peer-project locking and
// persistence for project_cross_project_date_rule_bindings owned by the
// planning domain inside the caller's *sql.Tx.
type DateRuleBindingsWriter interface {
	LockPeerProjects(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID string, bindings []planningmodel.CrossProjectDateRuleBinding) error
	PersistBindings(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID string, revision int64, bindings []planningmodel.CrossProjectDateRuleBinding) error
	VerifyEndpoint(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, endpoint planningmodel.CrossProjectPlanEndpoint, write bool) (planningmodel.DateRuleBindingVersion, error)
}

// PlanCoreWriter provides transactional planning operations for drafts,
// cross-project schedules and work-item collaborators.
type PlanCoreWriter interface {
	// Transactional writes to planning-owned tables.
	InsertRecordPlanRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, settings planningmodel.RecordPlanSettings) error
	SaveRecordPlanPlannedDurationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, days *int) error
	WriteTaskDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID string, set []planningmodel.TaskDependency, remove []string) error
	WritePlanActivityDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target planningmodel.PlanActivityEndpoint, set []planningmodel.PlanActivityEdge, remove []planningmodel.PlanActivityEndpoint) error
	SaveRecordTaskNodeBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, taskID, dueDate, nodeID string) error
	AppendRecordTaskNodeChangedTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID, taskID string, taskRevision int64, before, after string) error
	DeleteRecordPlanBaselinesForRecordTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
	CreateRecordPlanBaselineTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, configRevision int64, rootID, rootTypeID string, rootRevision int64, input planningmodel.CreateRecordPlanBaselineInput) (planningmodel.RecordPlanBaselineSummary, error)
	ApplyCreateRecordTaskTemplateTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, configRevision int64, parentID, templateID string, input planningmodel.CreateTaskTemplateApplyInput) ([]string, error)

	// Transactional reads, revision proofs and planning graph checks.
	LoadRecordPlanSettingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includePendingDateRules bool) (planningmodel.RecordPlanSettings, error)
	LoadTaskDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]planningmodel.TaskDependency, error)
	ValidateRecordTaskOwnerNodeTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, parentID string, parentRoleAssignments map[string][]string, nodeID string, requireUpdate bool) error
	CheckTaskTemplateReplayNodeAccessTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, parentID, templateID string, requireUpdate bool) error
	LoadTaskTemplateOwnerNodeWorkflowTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, parentID string) (planningmodel.TaskTemplateOwnerNodeWorkflow, error)
	SelectRecordPlanRowsTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string) ([]planningmodel.PlanRowCore, bool, error)
	ProjectRecordPlanActivitiesTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, rootRevision int64, rootRoleAssignments map[string][]string, settings planningmodel.RecordPlanSettings) ([]planningmodel.PlanRowCore, error)
	ProjectRecordPlanNodeDateAccessTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, rootStatus string, rootRoleAssignments map[string][]string, rows []planningmodel.PlanRowCore) error
	ProjectRecordPlanPlannedDurationsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, rows []planningmodel.PlanRowCore) error
	ProjectRecordPlanTaskEditAccessTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rows []planningmodel.PlanRowCore, lockGroups bool) error
	LoadEffectiveRecordPlanDateRulesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, flowRules []planningmodel.RecordPlanDateRule, override *[]planningmodel.RecordPlanDateRule) ([]planningmodel.RecordPlanDateRule, error)
	PlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, endpoint planningmodel.PlanActivityEndpoint) (planningmodel.PlanActivityRevision, error)
	RequirePlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, endpoint planningmodel.PlanActivityEndpoint, expected planningmodel.PlanActivityRevision) error
	RequirePlanActivityEndpointsTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, endpoints []planningmodel.PlanActivityEndpoint) error
	RequirePlanTaskEndpointsTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, endpoints []string) error
	RequirePlanTaskAncestorsVisibleTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, ids []string) error
	RequirePlanMutationReadScopeTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor) error
	CrossProjectPlanDependencyCycleTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint, predecessorProjectID string, predecessor planningmodel.PlanActivityEndpoint) (bool, error)
	PlanDependencyCycleProjectedTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint, predecessorProjectID string, added []planningmodel.PlanActivityEndpoint, projected []planningmodel.ProjectedPlanDependency) (bool, error)
	ValidatePlanActivityBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID, targetCategory, nodeID string, set []planningmodel.PlanActivityEdge) error
	ValidateTaskDependencyBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetCategory string, set []planningmodel.TaskDependency) error
	RequireTaskDependencyUpdateTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, recordID string) error
	BumpPlanDependencyRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, currentRevision int64) (int64, error)
	RefreshPlanDependencyRevisionAfterDeliverablesTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID string, currentRevision int64) (int64, error)
	CheckRecordTransitionPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, beforeCategory, afterCategory string, collectCause bool) (planningmodel.AutomationCause, error)
	CheckTaskPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, checkStart, checkFinish, collectCause bool) (planningmodel.AutomationCause, error)
	CheckPlanActivityPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (planningmodel.AutomationCause, error)
	PlanActivityRecordDoneTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) (bool, error)
	RecordHasPlanNodeDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error)
	ListCompletedTaskPlanNodeWakeOwnersTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, completedTaskIDs []string) ([]string, error)
	LoadTaskTemplatesRawTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64) ([]byte, error)
	VisibleTaskTemplateTypeIDsTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext) (map[string]bool, error)

	// Scheduling, date rule creation and work-item callbacks.
	RecordPlanDraftPermissionsTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, recordJSON, nodeFlowJSON []byte) (canEdit, canPublish bool, err error)
	RequireRecordPlanLivePublicationTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, recordJSON, nodeFlowJSON []byte) error
	RequireRecordSchedulePublicationTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, recordJSON []byte) error
	RequireDeliverableFieldPublicationTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, configRevision int64, recordJSON []byte, fields []string) error
	RequireDeliverableLinkPublicationTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, configRevision int64, relationID, sourceID, targetID string) error
	GenerateRecordPlanDeliverablesAtEpochTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, source planningmodel.DeliverableSourcePayload, epoch int64) error
	ValidatePlanDeliverableGenerationTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, source planningmodel.DeliverableSourcePayload, remaining *int, automation bool) error
	PrepareAddReviewElementDeliverableTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, sourceJSON []byte, flowConfigRevision, workflowEpoch int64, nodeJSON []byte, elementKey string) (func(context.Context) (string, error), error)
	RecoverTrimmedRecordReviewElementTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, deliverableID string) error
	TrimReviewElementDeliverableBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) error
	CheckPlanDeliverablesCompletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID, nodeID string, taskDeliverablesJSON []byte, plannedCategories map[string]string, collectCause bool) (planningmodel.AutomationCause, error)
	CheckTaskPlanDeliverablesCompletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID, typeID string, plannedCategories map[string]string, collectCause bool) (planningmodel.AutomationCause, error)
	RequireCrossProjectPlanEndpointTx(ctx context.Context, tx *sql.Tx, access planningmodel.PlanAccessContext, rootID string, endpoint planningmodel.PlanActivityEndpoint) error
	RequireCrossProjectMilestoneRuleDateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, endpoint planningmodel.PlanActivityEndpoint, date string) error
	BindCrossProjectDateRulePresets(seed planningmodel.CrossProjectPlanReference, nodeFlowJSON []byte, bindings []planningmodel.RecordPlanCrossProjectDateRulePresetBinding) ([]planningmodel.CrossProjectPlanDateRule, error)
	StageCrossProjectDateRulePresetsTx(ctx context.Context, tx *sql.Tx, tenantID string, rules []planningmodel.CrossProjectPlanDateRule) ([]planningmodel.StagedCrossProjectDateRuleChange, error)
	AppendCrossProjectPlanDateRuleEventTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID string, recordID string, recordRevision int64, input planningmodel.UpdateCrossProjectPlanDateRuleInput, operation string, offset int) error
	MarkRecordCreateDateRulesPendingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error
}

// Writer groups planning operations that share the caller's transaction.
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
