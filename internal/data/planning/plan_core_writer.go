package planning

import (
	"context"
	"database/sql"
	"encoding/json"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type planCoreWriter struct {
	service *Service
}

var _ planningtx.PlanCoreWriter = planCoreWriter{}

func (w planCoreWriter) effectiveWorkItem(ctx context.Context) workitemtx.Writer {
	writer := w.service.workItemWriter()
	ctxWriter := workitemtx.WriterFrom(ctx)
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

func (w planCoreWriter) accessFrom(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext) planAccess {
	return planAccessFromContext(tx, ctxAccess, w.effectiveWorkItem(ctx), w.service.projectEvents, w.service.automationDates)
}

func (w planCoreWriter) systemAccess(ctx context.Context, tx *sql.Tx, tenantID, projectID string) planAccess {
	return newSystemPlanAccess(tx, tenantID, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents, w.service.automationDates)
}

func planRowCoreFrom(row planningbiz.RecordPlanRow) planningmodel.PlanRowCore {
	return planningmodel.PlanRowCore{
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
		StatusColor:                 row.StatusColor,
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
		NodeScheduleVisible:         row.NodeScheduleVisible,
	}
}

func planRowFromCore(row planningmodel.PlanRowCore) planningbiz.RecordPlanRow {
	return planningbiz.RecordPlanRow{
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
		StatusColor:                 row.StatusColor,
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
		NodeScheduleVisible:         row.NodeScheduleVisible,
	}
}

func planRowsToCore(rows []planningbiz.RecordPlanRow) []planningmodel.PlanRowCore {
	result := make([]planningmodel.PlanRowCore, len(rows))
	for i, row := range rows {
		result[i] = planRowCoreFrom(row)
	}
	return result
}

func planRowsFromCore(rows []planningmodel.PlanRowCore) []planningbiz.RecordPlanRow {
	result := make([]planningbiz.RecordPlanRow, len(rows))
	for i, row := range rows {
		result[i] = planRowFromCore(row)
	}
	return result
}

func syncCoreRows(dst []planningmodel.PlanRowCore, src []planningbiz.RecordPlanRow) {
	for i := range dst {
		dst[i] = planRowCoreFrom(src[i])
	}
}

func planningCause(cause automationmodel.Cause) planningmodel.AutomationCause {
	return planningmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}
}

func (w planCoreWriter) InsertRecordPlanRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, settings planningbiz.RecordPlanSettings) error {
	return insertRecordPlanRevision(ctx, w.systemAccess(ctx, tx, tenantID, projectID), recordID, settings)
}

func (w planCoreWriter) SaveRecordPlanPlannedDurationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, days *int) error {
	return saveRecordPlanPlannedDuration(ctx, tx, tenantID, projectID, recordID, nodeID, days)
}

func (w planCoreWriter) WriteTaskDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID string, set []planningbiz.TaskDependency, remove []string) error {
	return writeTaskDependencyRows(ctx, tx, tenantID, projectID, targetID, set, remove)
}

func (w planCoreWriter) WritePlanActivityDependencyRowsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target planningmodel.PlanActivityEndpoint, set []planningmodel.PlanActivityEdge, remove []planningmodel.PlanActivityEndpoint) error {
	return writePlanActivityDependencyRows(ctx, tx, tenantID, projectID, rootID, target, set, remove)
}

func (w planCoreWriter) SaveRecordTaskNodeBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, taskID, dueDate, nodeID string) error {
	return saveRecordTaskNodeBinding(ctx, w.systemAccess(ctx, tx, tenantID, projectID), recordID, taskID, dueDate, nodeID)
}

func (w planCoreWriter) AppendRecordTaskNodeChangedTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, recordID, taskID string, taskRevision int64, before, after string) error {
	access := newPlanAccess(tx, actor, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents, w.service.automationDates)
	return appendRecordTaskNodeChanged(ctx, access, recordID, taskID, taskRevision, before, after)
}

func (w planCoreWriter) DeleteRecordPlanBaselinesForRecordTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	return deleteRecordPlanBaselinesForRecordTx(ctx, tx, tenantID, projectID, recordID)
}

func (w planCoreWriter) CreateRecordPlanBaselineTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, configRevision int64, rootID, rootTypeID string, rootRevision int64, input planningbiz.CreateRecordPlanBaselineInput) (planningbiz.RecordPlanBaselineSummary, error) {
	access := w.accessFrom(ctx, tx, ctxAccess)
	root, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, rootID)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	if rootTypeID != "" {
		root.TypeID = rootTypeID
	}
	if rootRevision != 0 {
		root.Revision = rootRevision
	}
	return createRecordPlanBaselineInTx(ctx, access, configRevision, root, input)
}

func (w planCoreWriter) ApplyCreateRecordTaskTemplateTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, configRevision int64, parentID, templateID string, input planningbiz.ApplyTaskTemplateInput) ([]string, error) {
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

func (w planCoreWriter) LoadRecordPlanSettingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includePendingDateRules bool) (planningbiz.RecordPlanSettings, error) {
	return loadRecordPlanSettingsProjection(ctx, tx, tenantID, projectID, recordID, includePendingDateRules)
}

func (w planCoreWriter) LoadTaskDependenciesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]planningbiz.TaskDependency, error) {
	return loadTaskDependencies(ctx, tx, tenantID, projectID, taskID)
}

func (w planCoreWriter) ValidateRecordTaskOwnerNodeTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, parentID string, parentRoleAssignments map[string][]string, nodeID string, requireUpdate bool) error {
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

func (w planCoreWriter) CheckTaskTemplateReplayNodeAccessTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, parentID, templateID string, requireUpdate bool) error {
	return checkTaskTemplateReplayNodeAccess(ctx, w.accessFrom(ctx, tx, ctxAccess), parentID, templateID, requireUpdate)
}

func (w planCoreWriter) LoadTaskTemplateOwnerNodeWorkflowTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, parentID string) (planningmodel.TaskTemplateOwnerNodeWorkflow, error) {
	return loadTaskTemplateOwnerNodeWorkflow(ctx, w.accessFrom(ctx, tx, ctxAccess), parentID)
}

func (w planCoreWriter) SelectRecordPlanRowsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string) ([]planningmodel.PlanRowCore, bool, error) {
	rows, truncated, err := selectRecordPlanRows(ctx, w.accessFrom(ctx, tx, ctxAccess), rootID)
	if err != nil {
		return nil, false, err
	}
	return planRowsToCore(rows), truncated, nil
}

func (w planCoreWriter) ProjectRecordPlanActivitiesTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, rootRevision int64, rootRoleAssignments map[string][]string, settings planningbiz.RecordPlanSettings) ([]planningmodel.PlanRowCore, error) {
	access := w.accessFrom(ctx, tx, ctxAccess)
	root := workitemmodel.Record{ID: rootID, Revision: rootRevision, RoleAssignments: rootRoleAssignments}
	rows, _, err := projectRecordPlanActivities(ctx, access, root, settings)
	if err != nil {
		return nil, err
	}
	return planRowsToCore(rows), nil
}

func (w planCoreWriter) ProjectRecordPlanNodeDateAccessTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, rootStatus string, rootRoleAssignments map[string][]string, rows []planningmodel.PlanRowCore) error {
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

func (w planCoreWriter) ProjectRecordPlanPlannedDurationsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, rows []planningmodel.PlanRowCore) error {
	converted := planRowsFromCore(rows)
	if err := projectRecordPlanPlannedDurations(ctx, tx, tenantID, projectID, converted); err != nil {
		return err
	}
	syncCoreRows(rows, converted)
	return nil
}

func (w planCoreWriter) ProjectRecordPlanTaskEditAccessTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rows []planningmodel.PlanRowCore, lockGroups bool) error {
	converted := planRowsFromCore(rows)
	if err := projectRecordPlanTaskEditAccess(ctx, w.accessFrom(ctx, tx, ctxAccess), converted, lockGroups); err != nil {
		return err
	}
	syncCoreRows(rows, converted)
	return nil
}

func (w planCoreWriter) LoadEffectiveRecordPlanDateRulesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, flowRules []planningbiz.RecordPlanDateRule, override *[]planningbiz.RecordPlanDateRule) ([]planningbiz.RecordPlanDateRule, error) {
	return loadEffectiveRecordPlanDateRulesWithFlow(ctx, tx, tenantID, projectID, rootID, flowRules, override)
}

func (w planCoreWriter) PlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, endpoint planningmodel.PlanActivityEndpoint) (planningbiz.PlanActivityRevision, error) {
	return w.accessFrom(ctx, tx, ctxAccess).planActivityRevision(ctx, rootID, endpoint)
}

func (w planCoreWriter) RequirePlanActivityRevisionTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, endpoint planningmodel.PlanActivityEndpoint, expected planningbiz.PlanActivityRevision) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanActivityRevision(ctx, rootID, endpoint, expected)
}

func (w planCoreWriter) RequirePlanActivityEndpointsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, endpoints []planningmodel.PlanActivityEndpoint) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanActivityEndpoints(ctx, rootID, endpoints)
}

func (w planCoreWriter) RequirePlanTaskEndpointsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, endpoints []string) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanTaskEndpoints(ctx, rootID, endpoints)
}

func (w planCoreWriter) RequirePlanTaskAncestorsVisibleTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, ids []string) error {
	return w.accessFrom(ctx, tx, ctxAccess).requirePlanTaskAncestorsVisible(ctx, ids)
}

func (w planCoreWriter) RequirePlanMutationReadScopeTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor) error {
	if !actor.IsApplication() {
		return nil
	}
	return appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false)
}

func (w planCoreWriter) CrossProjectPlanDependencyCycleTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint, predecessorProjectID string, predecessor planningmodel.PlanActivityEndpoint) (bool, error) {
	return crossProjectPlanDependencyCycle(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, predecessor)
}

func (w planCoreWriter) PlanDependencyCycleProjectedTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint, predecessorProjectID string, added []planningmodel.PlanActivityEndpoint, projected []planningmodel.ProjectedPlanDependency) (bool, error) {
	return planDependencyCycleProjected(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, added, projected)
}

func (w planCoreWriter) ValidatePlanActivityBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID, targetCategory, nodeID string, set []planningmodel.PlanActivityEdge) error {
	return validatePlanActivityBoundaries(ctx, tx, tenantID, projectID, targetID, targetCategory, nodeID, set)
}

func (w planCoreWriter) ValidateTaskDependencyBoundariesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetCategory string, set []planningbiz.TaskDependency) error {
	return validateTaskDependencyBoundaries(ctx, tx, tenantID, projectID, targetCategory, set)
}

func (w planCoreWriter) RequireTaskDependencyUpdateTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, recordID string) error {
	access := w.accessFrom(ctx, tx, ctxAccess)
	record, err := findRecord(ctx, tx, ctxAccess.Actor.TenantID(), ctxAccess.ProjectID, recordID)
	if err != nil {
		return err
	}
	return requireTaskDependencyUpdate(ctx, access, record)
}

func (w planCoreWriter) BumpPlanDependencyRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, currentRevision int64) (int64, error) {
	access := w.systemAccess(ctx, tx, tenantID, projectID)
	record := workitemmodel.Record{ID: recordID, Revision: currentRevision}
	if err := bumpPlanDependencyRevision(ctx, access, &record); err != nil {
		return 0, err
	}
	return record.Revision, nil
}

func (w planCoreWriter) RefreshPlanDependencyRevisionAfterDeliverablesTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, recordID string, currentRevision int64) (int64, error) {
	access := newPlanAccess(tx, actor, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents, w.service.automationDates)
	record := workitemmodel.Record{ID: recordID, Revision: currentRevision}
	if err := refreshPlanDependencyRevisionAfterDeliverables(ctx, access, &record); err != nil {
		return 0, err
	}
	return record.Revision, nil
}

func (w planCoreWriter) CheckRecordTransitionPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, beforeCategory, afterCategory string, collectCause bool) (planningmodel.AutomationCause, error) {
	cause, err := checkRecordTransitionPredecessors(ctx, tx, tenantID, projectID, recordID, predecessorIDs, beforeCategory, afterCategory, collectCause)
	return planningCause(cause), err
}

func (w planCoreWriter) CheckTaskPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string, checkStart, checkFinish, collectCause bool) (planningmodel.AutomationCause, error) {
	cause, err := checkTaskPredecessors(ctx, tx, tenantID, projectID, recordID, predecessorIDs, checkStart, checkFinish, collectCause)
	return planningCause(cause), err
}

func (w planCoreWriter) CheckPlanActivityPredecessorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (planningmodel.AutomationCause, error) {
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

func (w planCoreWriter) VisibleTaskTemplateTypeIDsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext) (map[string]bool, error) {
	return visibleTaskTemplateTypeIDs(ctx, w.accessFrom(ctx, tx, ctxAccess))
}

type encodedRecordPayload struct {
	Record          workitemmodel.Record `json:"record"`
	InactiveRoleIDs []string             `json:"inactiveRoleIds,omitempty"`
}

func decodeRecordJSON(raw []byte) (workitemmodel.Record, error) {
	var record workitemmodel.Record
	if len(raw) == 0 {
		return record, nil
	}
	var payload encodedRecordPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return record, err
	}
	payload.Record.SetInactiveRoleIDs(payload.InactiveRoleIDs)
	return payload.Record, nil
}

func decodeNodeFlowJSON(raw []byte) (*workitemmodel.RecordFlowSnapshot, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var flow configmodel.ProjectNodeFlow
	if err := json.Unmarshal(raw, &flow); err != nil {
		return nil, err
	}
	return &workitemmodel.RecordFlowSnapshot{NodeFlow: &flow}, nil
}

func decodeDeliverableSourcePayload(payload planningmodel.DeliverableSourcePayload) (deliverableSource, error) {
	rec, err := decodeRecordJSON(payload.RecordJSON)
	if err != nil {
		return deliverableSource{}, err
	}
	source := deliverableSource{
		record:            rec,
		isTask:            payload.IsTask,
		configRevision:    payload.ConfigRevision,
		deliverableBudget: payload.DeliverableBudget,
	}
	if len(payload.NodeFlowJSON) > 0 {
		var nf configmodel.ProjectNodeFlow
		if err := json.Unmarshal(payload.NodeFlowJSON, &nf); err != nil {
			return deliverableSource{}, err
		}
		source.nodeFlow = &nf
	}
	if len(payload.TaskDeliverablesJSON) > 0 {
		var td configmodel.ProjectPlanDeliverables
		if err := json.Unmarshal(payload.TaskDeliverablesJSON, &td); err != nil {
			return deliverableSource{}, err
		}
		source.taskDeliverables = &td
	}
	return source, nil
}

func (w planCoreWriter) RecordPlanDraftPermissionsTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, recordJSON, nodeFlowJSON []byte) (bool, bool, error) {
	rec, err := decodeRecordJSON(recordJSON)
	if err != nil {
		return false, false, err
	}
	flow, err := decodeNodeFlowJSON(nodeFlowJSON)
	if err != nil {
		return false, false, err
	}
	return recordPlanDraftPermissions(ctx, w.accessFrom(ctx, tx, ctxAccess), rec, flow)
}

func (w planCoreWriter) RequireRecordPlanLivePublicationTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, recordJSON, nodeFlowJSON []byte) error {
	rec, err := decodeRecordJSON(recordJSON)
	if err != nil {
		return err
	}
	flow, err := decodeNodeFlowJSON(nodeFlowJSON)
	if err != nil {
		return err
	}
	return requireRecordPlanLivePublication(ctx, w.accessFrom(ctx, tx, ctxAccess), rec, flow)
}

func (w planCoreWriter) RequireRecordSchedulePublicationTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, recordJSON []byte) error {
	rec, err := decodeRecordJSON(recordJSON)
	if err != nil {
		return err
	}
	return requireRecordSchedulePublication(ctx, w.accessFrom(ctx, tx, ctxAccess), rec)
}

func (w planCoreWriter) RequireDeliverableFieldPublicationTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, configRevision int64, recordJSON []byte, fields []string) error {
	rec, err := decodeRecordJSON(recordJSON)
	if err != nil {
		return err
	}
	return requireDeliverableFieldPublication(ctx, w.accessFrom(ctx, tx, ctxAccess), configRevision, rec, fields)
}

func (w planCoreWriter) RequireDeliverableLinkPublicationTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, configRevision int64, relationID, sourceID, targetID string) error {
	return requireDeliverableLinkPublication(ctx, w.accessFrom(ctx, tx, ctxAccess), configRevision, workitemmodel.Link{
		RelationID: relationID, SourceID: sourceID, TargetID: targetID,
	})
}

func (w planCoreWriter) GenerateRecordPlanDeliverablesAtEpochTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, payload planningmodel.DeliverableSourcePayload, epoch int64) error {
	source, err := decodeDeliverableSourcePayload(payload)
	if err != nil {
		return err
	}
	return generateRecordPlanDeliverablesAtEpoch(ctx, w.accessFrom(ctx, tx, ctxAccess), source, epoch)
}

func (w planCoreWriter) ValidatePlanDeliverableGenerationTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, payload planningmodel.DeliverableSourcePayload, remaining *int, automation bool) error {
	source, err := decodeDeliverableSourcePayload(payload)
	if err != nil {
		return err
	}
	return validatePlanDeliverableGeneration(ctx, w.accessFrom(ctx, tx, ctxAccess), source, remaining, automation)
}

func (w planCoreWriter) PrepareAddReviewElementDeliverableTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, sourceJSON []byte, flowConfigRevision, workflowEpoch int64, nodeJSON []byte, elementKey string) (func(context.Context) (string, error), error) {
	source, err := decodeRecordJSON(sourceJSON)
	if err != nil {
		return nil, err
	}
	var node configmodel.ProjectWorkflowNode
	if err := json.Unmarshal(nodeJSON, &node); err != nil {
		return nil, err
	}
	return prepareAddReviewElementDeliverable(ctx, w.accessFrom(ctx, tx, ctxAccess), source, flowConfigRevision, workflowEpoch, node, elementKey)
}

func (w planCoreWriter) RecoverTrimmedRecordReviewElementTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, deliverableID string) error {
	return recoverTrimmedRecordReviewElement(ctx, w.accessFrom(ctx, tx, ctxAccess), deliverableID)
}

func (w planCoreWriter) TrimReviewElementDeliverableBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) error {
	return trimReviewElementDeliverableBindingTx(ctx, tx, tenantID, projectID, deliverableID, attempt)
}

func (w planCoreWriter) CheckPlanDeliverablesCompletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID, nodeID string, taskDeliverablesJSON []byte, plannedCategories map[string]string, collectCause bool) (planningmodel.AutomationCause, error) {
	var plan *configmodel.ProjectPlanDeliverables
	if len(taskDeliverablesJSON) > 0 {
		var parsed configmodel.ProjectPlanDeliverables
		if err := json.Unmarshal(taskDeliverablesJSON, &parsed); err != nil {
			return planningmodel.AutomationCause{}, err
		}
		plan = &parsed
	}
	cause, err := checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, recordID, nodeID, plan, plannedCategories, collectCause)
	return planningCause(cause), err
}

func (w planCoreWriter) CheckTaskPlanDeliverablesCompletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordID, typeID string, plannedCategories map[string]string, collectCause bool) (planningmodel.AutomationCause, error) {
	cause, err := checkTaskPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, recordID, typeID, plannedCategories, collectCause)
	return planningCause(cause), err
}

func (w planCoreWriter) RequireCrossProjectPlanEndpointTx(ctx context.Context, tx *sql.Tx, ctxAccess planningmodel.PlanAccessContext, rootID string, endpoint planningmodel.PlanActivityEndpoint) error {
	return requireCrossProjectPlanEndpoint(ctx, w.accessFrom(ctx, tx, ctxAccess), rootID, endpoint)
}

func (w planCoreWriter) RequireCrossProjectMilestoneRuleDateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, endpoint planningmodel.PlanActivityEndpoint, date string) error {
	return requireCrossProjectMilestoneRuleDate(ctx, w.systemAccess(ctx, tx, tenantID, projectID), projectID, endpoint, date)
}

func (w planCoreWriter) BindCrossProjectDateRulePresets(seed CrossProjectPlanReference, nodeFlowJSON []byte, bindings []RecordPlanCrossProjectDateRulePresetBinding) ([]CrossProjectPlanDateRule, error) {
	var flow configmodel.ProjectNodeFlow
	if err := json.Unmarshal(nodeFlowJSON, &flow); err != nil {
		return nil, err
	}
	return bindCrossProjectDateRulePresets(seed, &flow, bindings)
}

func (w planCoreWriter) StageCrossProjectDateRulePresetsTx(ctx context.Context, tx *sql.Tx, tenantID string, rules []CrossProjectPlanDateRule) ([]planningmodel.StagedCrossProjectDateRuleChange, error) {
	return stageCrossProjectDateRulePresets(ctx, w.systemAccess(ctx, tx, tenantID, ""), rules)
}

func (w planCoreWriter) AppendCrossProjectPlanDateRuleEventTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, recordID string, recordRevision int64, input planningbiz.UpdateCrossProjectPlanDateRuleInput, operation string, offset int) error {
	access := newPlanAccess(tx, actor, projectID, w.effectiveWorkItem(ctx), w.service.projectEvents, w.service.automationDates)
	return appendCrossProjectPlanDateRuleEvent(ctx, access, workitemmodel.Record{ID: recordID, Revision: recordRevision}, input, operation, offset)
}

func (w planCoreWriter) MarkRecordCreateDateRulesPendingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	return markRecordCreateDateRulesPendingTx(ctx, tx, tenantID, projectID, recordID)
}
