package planning

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/workitemkit"
)

type planCoreWriter struct {
	service *Service
}

var _ planningkit.PlanCoreWriter = planCoreWriter{}

func (w planCoreWriter) effectiveWorkItem(ctx context.Context) workitemkit.Writer {
	writer := w.service.workItemWriter()
	ctxWriter := workitemkit.WriterFrom(ctx)
	if writer.RecordPipeline == nil {
		writer.RecordPipeline = ctxWriter.RecordPipeline
	}
	if writer.RecordCommands == nil {
		writer.RecordCommands = ctxWriter.RecordCommands
	}
	if writer.RecordNodeReads == nil {
		writer.RecordNodeReads = ctxWriter.RecordNodeReads
	}
	if writer.IdempotencyReceipts == nil {
		writer.IdempotencyReceipts = ctxWriter.IdempotencyReceipts
	}
	return writer
}

func (w planCoreWriter) accessFrom(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext) planAccess {
	return planAccessFromContext(tx, ctxAccess, w.effectiveWorkItem(ctx), w.service.projectEvents)
}

func (w planCoreWriter) systemAccess(ctx context.Context, tx *sql.Tx, tenantID, projectID string) planAccess {
	return newSystemPlanAccess(tx, tenantID, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents)
}

func planRowCoreFrom(row RecordPlanRow) planningkit.PlanRowCore {
	return planningkit.PlanRowCore{
		ID:                          row.ID,
		ParentID:                    row.ParentID,
		RecordID:                    row.RecordID,
		RecordRevision:              row.RecordRevision,
		WorkItemRevision:            row.WorkItemRevision,
		ActivityRevision:            row.ActivityRevision,
		NodeID:                      row.NodeID,
		MilestoneID:                 row.MilestoneID,
		IsMilestone:                 row.IsMilestone,
		Kind:                        row.Kind,
		Title:                       row.Title,
		Status:                      row.Status,
		StatusName:                  row.StatusName,
		StatusCategory:              row.StatusCategory,
		Schedule:                    row.Schedule,
		BaseDurationWorkdays:        row.BaseDurationWorkdays,
		PlannedDurationWorkdays:     row.PlannedDurationWorkdays,
		PredecessorIDs:              row.PredecessorIDs,
		TaskDependencies:            row.TaskDependencies,
		CanEditTaskDependencies:     row.CanEditTaskDependencies,
		ActivityDependencies:        row.ActivityDependencies,
		CanEditActivityDependencies: row.CanEditActivityDependencies,
		CanEditDraftAssignees:       row.CanEditDraftAssignees,
		CanCoverTaskDates:           row.CanCoverTaskDates,
		CanEditMilestoneDue:         row.CanEditMilestoneDue,
		AssigneeIDs:                 row.AssigneeIDs,
		GeneratedDeliverables:       row.GeneratedDeliverables,
		ActualStartAt:               row.ActualStartAt,
		ActualEndAt:                 row.ActualEndAt,
		CriticalPath:                row.CriticalPath,
		BaselineSchedule:            row.BaselineSchedule,
		ElementsTotal:               row.ElementsTotal,
		ElementsSatisfied:           row.ElementsSatisfied,
		ElementsBlocking:            row.ElementsBlocking,
		NodeScheduleVisible:         row.nodeScheduleVisible,
	}
}

func planRowFromCore(row planningkit.PlanRowCore) RecordPlanRow {
	return RecordPlanRow{
		ID:                          row.ID,
		ParentID:                    row.ParentID,
		RecordID:                    row.RecordID,
		RecordRevision:              row.RecordRevision,
		WorkItemRevision:            row.WorkItemRevision,
		ActivityRevision:            row.ActivityRevision,
		NodeID:                      row.NodeID,
		MilestoneID:                 row.MilestoneID,
		IsMilestone:                 row.IsMilestone,
		Kind:                        row.Kind,
		Title:                       row.Title,
		Status:                      row.Status,
		StatusName:                  row.StatusName,
		StatusCategory:              row.StatusCategory,
		Schedule:                    row.Schedule,
		BaseDurationWorkdays:        row.BaseDurationWorkdays,
		PlannedDurationWorkdays:     row.PlannedDurationWorkdays,
		PredecessorIDs:              row.PredecessorIDs,
		TaskDependencies:            row.TaskDependencies,
		CanEditTaskDependencies:     row.CanEditTaskDependencies,
		ActivityDependencies:        row.ActivityDependencies,
		CanEditActivityDependencies: row.CanEditActivityDependencies,
		CanEditDraftAssignees:       row.CanEditDraftAssignees,
		CanCoverTaskDates:           row.CanCoverTaskDates,
		CanEditMilestoneDue:         row.CanEditMilestoneDue,
		AssigneeIDs:                 row.AssigneeIDs,
		GeneratedDeliverables:       row.GeneratedDeliverables,
		ActualStartAt:               row.ActualStartAt,
		ActualEndAt:                 row.ActualEndAt,
		CriticalPath:                row.CriticalPath,
		BaselineSchedule:            row.BaselineSchedule,
		ElementsTotal:               row.ElementsTotal,
		ElementsSatisfied:           row.ElementsSatisfied,
		ElementsBlocking:            row.ElementsBlocking,
		nodeScheduleVisible:         row.NodeScheduleVisible,
	}
}

func planRowsToCore(rows []RecordPlanRow) []planningkit.PlanRowCore {
	result := make([]planningkit.PlanRowCore, len(rows))
	for i, row := range rows {
		result[i] = planRowCoreFrom(row)
	}
	return result
}

func planRowsFromCore(rows []planningkit.PlanRowCore) []RecordPlanRow {
	result := make([]RecordPlanRow, len(rows))
	for i, row := range rows {
		result[i] = planRowFromCore(row)
	}
	return result
}

func syncCoreRows(dst []planningkit.PlanRowCore, src []RecordPlanRow) {
	for i := range dst {
		dst[i] = planRowCoreFrom(src[i])
	}
}

func planningCause(cause automationkit.Cause) planningkit.AutomationCause {
	return planningkit.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}
}

func (w planCoreWriter) InsertRecordPlanRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, settings RecordPlanSettings) error {
	return insertRecordPlanRevision(ctx, w.systemAccess(ctx, tx, tenantID, projectID), recordID, settings)
}

func (w planCoreWriter) SaveRecordPlanPlannedDurationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, days *int) error {
	return saveRecordPlanPlannedDuration(ctx, tx, tenantID, projectID, recordID, nodeID, days)
}

func (w planCoreWriter) WriteTaskDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID string, set []TaskDependency, remove []string) error {
	return writeTaskDependencyRows(ctx, tx, tenantID, projectID, targetID, set, remove)
}

func (w planCoreWriter) WritePlanActivityDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target planningkit.PlanActivityEndpoint, set []planningkit.PlanActivityEdge, remove []planningkit.PlanActivityEndpoint) error {
	return writePlanActivityDependencyRows(ctx, tx, tenantID, projectID, rootID, target, set, remove)
}

func (w planCoreWriter) SaveRecordTaskNodeBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, taskID, dueDate, nodeID string) error {
	return saveRecordTaskNodeBinding(ctx, w.systemAccess(ctx, tx, tenantID, projectID), recordID, taskID, dueDate, nodeID)
}

func (w planCoreWriter) AppendRecordTaskNodeChangedTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, taskID string, taskRevision int64, before, after string) error {
	access := newPlanAccess(tx, actor, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents)
	return appendRecordTaskNodeChanged(ctx, access, recordID, taskID, taskRevision, before, after)
}

func (w planCoreWriter) DeleteRecordPlanBaselinesForRecordTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	return deleteRecordPlanBaselinesForRecordTx(ctx, tx, tenantID, projectID, recordID)
}

func (w planCoreWriter) CreateRecordPlanBaselineTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, configRevision int64, rootID, rootTypeID string, rootRevision int64, input CreateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error) {
	access := w.accessFrom(ctx, tx, ctxAccess)
	root, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, rootID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if rootTypeID != "" {
		root.TypeID = rootTypeID
	}
	if rootRevision != 0 {
		root.Revision = rootRevision
	}
	return createRecordPlanBaselineInTx(ctx, access, configRevision, root, input)
}

func (w planCoreWriter) ApplyCreateRecordTaskTemplateTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, configRevision int64, parentID, templateID string, input ApplyTaskTemplateInput) ([]string, error) {
	access := w.accessFrom(ctx, tx, ctxAccess)
	parent, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, parentID)
	if err != nil {
		return nil, err
	}
	templates, err := loadTaskTemplates(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, configRevision)
	if err != nil {
		return nil, err
	}
	template, found := indexBy(templates, func(item configmodel.TaskTemplate) string { return item.ID })[templateID]
	if !found {
		return nil, taskTemplateNotFound()
	}
	digest, err := taskTemplateRequestDigest(input)
	if err != nil {
		return nil, err
	}
	result, err := applyTaskTemplateInTransaction(ctx, access, parent, configRevision, template, input, digest, true)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(result.Items))
	for _, task := range result.Items {
		ids = append(ids, task.ID)
	}
	return ids, nil
}

func (w planCoreWriter) LoadRecordPlanSettingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includePendingDateRules bool) (RecordPlanSettings, error) {
	return loadRecordPlanSettingsProjection(ctx, tx, tenantID, projectID, recordID, includePendingDateRules)
}

func (w planCoreWriter) LoadTaskDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]TaskDependency, error) {
	return loadTaskDependencies(ctx, tx, tenantID, projectID, taskID)
}

func (w planCoreWriter) ValidateRecordTaskOwnerNodeTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, parentID string, parentRoleAssignments map[string][]string, nodeID string, requireUpdate bool) error {
	access := w.accessFrom(ctx, tx, ctxAccess)
	parent, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, parentID)
	if err != nil {
		return err
	}
	if parentRoleAssignments != nil {
		parent.RoleAssignments = parentRoleAssignments
	}
	return validateRecordTaskOwnerNode(ctx, access, parent, nodeID, requireUpdate)
}

func (w planCoreWriter) CheckTaskTemplateReplayNodeAccessTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, parentID, templateID string, requireUpdate bool) error {
	return checkTaskTemplateReplayNodeAccess(ctx, w.accessFrom(ctx, tx, ctxAccess), parentID, templateID, requireUpdate)
}

func (w planCoreWriter) LoadTaskTemplateOwnerNodeWorkflowTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, parentID string) (planningkit.TaskTemplateOwnerNodeWorkflow, error) {
	return loadTaskTemplateOwnerNodeWorkflow(ctx, w.accessFrom(ctx, tx, ctxAccess), parentID)
}

func (w planCoreWriter) SelectRecordPlanRowsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string) ([]planningkit.PlanRowCore, bool, error) {
	rows, truncated, err := selectRecordPlanRows(ctx, w.accessFrom(ctx, tx, ctxAccess), rootID)
	if err != nil {
		return nil, false, err
	}
	return planRowsToCore(rows), truncated, nil
}

func (w planCoreWriter) ProjectRecordPlanActivitiesTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string, rootRevision int64, rootRoleAssignments map[string][]string, settings RecordPlanSettings) ([]planningkit.PlanRowCore, error) {
	access := w.accessFrom(ctx, tx, ctxAccess)
	root := workitemkit.Record{ID: rootID, Revision: rootRevision, RoleAssignments: rootRoleAssignments}
	rows, _, err := projectRecordPlanActivities(ctx, access, root, settings)
	if err != nil {
		return nil, err
	}
	return planRowsToCore(rows), nil
}

func (w planCoreWriter) ProjectRecordPlanNodeDateAccessTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string, rootStatus string, rootRoleAssignments map[string][]string, rows []planningkit.PlanRowCore) error {
	access := w.accessFrom(ctx, tx, ctxAccess)
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, rootID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return err
	}
	root, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, rootID)
	if err != nil {
		return err
	}
	if rootStatus != "" {
		root.Status = rootStatus
	}
	if rootRoleAssignments != nil {
		root.RoleAssignments = rootRoleAssignments
	}
	converted := planRowsFromCore(rows)
	if err := projectRecordPlanNodeDateAccess(ctx, access, root, *flow, converted); err != nil {
		return err
	}
	syncCoreRows(rows, converted)
	return nil
}

func (w planCoreWriter) ProjectRecordPlanPlannedDurationsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, rows []planningkit.PlanRowCore) error {
	converted := planRowsFromCore(rows)
	if err := projectRecordPlanPlannedDurations(ctx, tx, tenantID, projectID, converted); err != nil {
		return err
	}
	syncCoreRows(rows, converted)
	return nil
}

func (w planCoreWriter) ProjectRecordPlanTaskEditAccessTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rows []planningkit.PlanRowCore, lockGroups bool) error {
	converted := planRowsFromCore(rows)
	if err := projectRecordPlanTaskEditAccess(ctx, w.accessFrom(ctx, tx, ctxAccess), converted, lockGroups); err != nil {
		return err
	}
	syncCoreRows(rows, converted)
	return nil
}

func (w planCoreWriter) LoadEffectiveRecordPlanDateRulesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, flowRules []RecordPlanDateRule, override *[]RecordPlanDateRule) ([]RecordPlanDateRule, error) {
	return loadEffectiveRecordPlanDateRulesWithFlow(ctx, tx, tenantID, projectID, rootID, flowRules, override)
}

func (w planCoreWriter) PlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string, endpoint planningkit.PlanActivityEndpoint) (PlanActivityRevision, error) {
	return w.accessFrom(ctx, tx, ctxAccess).planActivityRevision(ctx, rootID, endpoint)
}

func (w planCoreWriter) RequirePlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string, endpoint planningkit.PlanActivityEndpoint, expected PlanActivityRevision) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanActivityRevision(ctx, rootID, endpoint, expected)
}

func (w planCoreWriter) RequirePlanActivityEndpointsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string, endpoints []planningkit.PlanActivityEndpoint) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanActivityEndpoints(ctx, rootID, endpoints)
}

func (w planCoreWriter) RequirePlanTaskEndpointsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, rootID string, endpoints []string) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanTaskEndpoints(ctx, rootID, endpoints)
}

func (w planCoreWriter) RequirePlanTaskAncestorsVisibleTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, ids []string) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanTaskAncestorsVisible(ctx, ids)
}

func (w planCoreWriter) RequirePlanMutationReadScopeTx(ctx context.Context, tx *sql.Tx, actor Actor) error {
	if !actor.IsApplication() {
		return nil
	}
	return appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false)
}

func (w planCoreWriter) CrossProjectPlanDependencyCycleTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningkit.PlanActivityEndpoint, predecessorProjectID string, predecessor planningkit.PlanActivityEndpoint) (bool, error) {
	return crossProjectPlanDependencyCycle(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, predecessor)
}

func (w planCoreWriter) PlanDependencyCycleProjectedTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningkit.PlanActivityEndpoint, predecessorProjectID string, added []planningkit.PlanActivityEndpoint, projected []planningkit.ProjectedPlanDependency) (bool, error) {
	return planDependencyCycleProjected(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, added, projected)
}

func (w planCoreWriter) ValidatePlanActivityBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID, targetCategory, nodeID string, set []planningkit.PlanActivityEdge) error {
	return validatePlanActivityBoundaries(ctx, tx, tenantID, projectID, targetID, targetCategory, nodeID, set)
}

func (w planCoreWriter) ValidateTaskDependencyBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetCategory string, set []TaskDependency) error {
	return validateTaskDependencyBoundaries(ctx, tx, tenantID, projectID, targetCategory, set)
}

func (w planCoreWriter) RequireTaskDependencyUpdateTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext, recordID string) error {
	access := w.accessFrom(ctx, tx, ctxAccess)
	record, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, recordID)
	if err != nil {
		return err
	}
	return requireTaskDependencyUpdate(ctx, access, record)
}

func (w planCoreWriter) BumpPlanDependencyRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, currentRevision int64) (int64, error) {
	access := w.systemAccess(ctx, tx, tenantID, projectID)
	record := workitemkit.Record{ID: recordID, Revision: currentRevision}
	if err := bumpPlanDependencyRevision(ctx, access, &record); err != nil {
		return 0, err
	}
	return record.Revision, nil
}

func (w planCoreWriter) RefreshPlanDependencyRevisionAfterDeliverablesTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, currentRevision int64) (int64, error) {
	access := newPlanAccess(tx, actor, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents)
	record := workitemkit.Record{ID: recordID, Revision: currentRevision}
	if err := refreshPlanDependencyRevisionAfterDeliverables(ctx, access, &record); err != nil {
		return 0, err
	}
	return record.Revision, nil
}

func (w planCoreWriter) CheckRecordTransitionPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, beforeCategory, afterCategory string, collectCause bool) (planningkit.AutomationCause, error) {
	cause, err := checkRecordTransitionPredecessors(ctx, tx, tenantID, projectID, recordID, predecessorIDs, beforeCategory, afterCategory, collectCause)
	return planningCause(cause), err
}

func (w planCoreWriter) CheckTaskPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, checkStart, checkFinish, collectCause bool) (planningkit.AutomationCause, error) {
	cause, err := checkTaskPredecessors(ctx, tx, tenantID, projectID, recordID, predecessorIDs, checkStart, checkFinish, collectCause)
	return planningCause(cause), err
}

func (w planCoreWriter) CheckPlanActivityPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (planningkit.AutomationCause, error) {
	cause, err := checkPlanActivityPredecessorsWithLocalNodes(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, completedLocalNodes)
	return planningCause(cause), err
}

func (w planCoreWriter) PlanActivityRecordDoneTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) (bool, error) {
	return planActivityRecordDone(ctx, tx, tenantID, projectID, recordID, nodeID)
}

func (w planCoreWriter) RecordHasPlanNodeDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
	return recordHasPlanNodeDependencies(ctx, tx, tenantID, projectID, recordID)
}

func (w planCoreWriter) ListCompletedTaskPlanNodeWakeOwnersTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, completedTaskIDs []string) ([]string, error) {
	return listCompletedTaskPlanNodeWakeOwners(ctx, tx, tenantID, projectID, completedTaskIDs)
}

func (w planCoreWriter) LoadTaskTemplatesRawTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64) ([]byte, error) {
	return loadTaskTemplatesRaw(ctx, tx, tenantID, projectID, configRevision)
}

func (w planCoreWriter) VisibleTaskTemplateTypeIDsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningkit.PlanAccessContext) (map[string]bool, error) {
	return visibleTaskTemplateTypeIDs(ctx, w.accessFrom(ctx, tx, ctxAccess))
}
