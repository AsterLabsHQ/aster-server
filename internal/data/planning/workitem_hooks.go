package planning

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func planningActorFromWorkItem(actor workitemmodel.Actor) planningbiz.Actor {
	return planningbiz.Actor{
		Subject:        actor.Subject,
		Bearer:         actor.Bearer,
		RequestID:      actor.RequestID,
		SystemTenantID: actor.SystemTenantID,
	}
}

func workItemActorFromPlanning(actor planningbiz.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{
		Subject:        actor.Subject,
		Bearer:         actor.Bearer,
		RequestID:      actor.RequestID,
		SystemTenantID: actor.SystemTenantID,
	}
}

func (s *Service) hookAccess(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool) planAccess {
	access := newPlanAccess(tx, planningActorFromWorkItem(actor), projectID, s.effectiveWorkItem(ctx), s.projectEvents, s.automationDates)
	access.admin = admin
	access.projectEditor = !admin
	access.writing = writing
	return access
}

func deliverableSourceFromWorkItem(source workitemmodel.DeliverableSource) deliverableSource {
	return deliverableSource{
		record:            source.Record,
		isTask:            source.IsTask,
		configRevision:    source.ConfigRevision,
		nodeFlow:          source.NodeFlow,
		taskDeliverables:  source.TaskDeliverables,
		deliverableBudget: source.DeliverableBudget,
	}
}

func recordStatusCategory(workflow *configmodel.Workflow, status string) string {
	if workflow == nil {
		return ""
	}
	for _, entry := range workflow.Statuses {
		if entry.ID == status {
			return entry.Category
		}
	}
	return ""
}

// RequireDeliverableLinkPublication enforces plan draft/live publication rules
// when mutating links touching configured deliverable relation ports.
func (s *Service) RequireDeliverableLinkPublication(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin bool, configRevision int64, link workitemmodel.Link) error {
	if admin {
		return nil
	}
	ctx = planningtx.WithWriter(ctx, s.Writer())
	access := s.hookAccess(ctx, tx, actor, projectID, admin, true)
	return requireDeliverableLinkPublication(ctx, access, configRevision, link)
}

// RecordCreationPlanningHooks extends the common hooks with template selection,
// application, receipt replay and date rules for the public and import commands.
func (s *Service) RecordCreationPlanningHooks() workitemtx.PlanningHooks {
	hooks := s.WorkItemPlanningHooks()
	bindCtx := func(ctx context.Context) context.Context {
		return planningtx.WithWriter(ctx, s.Writer())
	}
	hooks.RecordPendingDateRuleOnCreate = workitemtx.PendingDateRuleOnCreateHooks{
		Plan: func(ctx context.Context, actor workitemmodel.Actor, projectID string, input workitemmodel.CreateWorkItemInput, key string, resolve workitemtx.ResolvePreset) workitemmodel.DateRulePlan {
			ctx = bindCtx(ctx)
			return s.planCreateRecordDateRules(ctx, planningActorFromWorkItem(actor), projectID, input, key, resolve)
		},
		Apply: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, record workitemmodel.Record, nodeFlow *configmodel.ProjectNodeFlow, plan workitemmodel.DateRulePlan, peersLocked bool) (workitemmodel.Record, error) {
			ctx = bindCtx(ctx)
			access := s.hookAccess(ctx, tx, actor, projectID, admin, writing)
			var flow *workitemmodel.RecordFlowSnapshot
			if nodeFlow != nil {
				flow = &workitemmodel.RecordFlowSnapshot{NodeFlow: nodeFlow}
			}
			datePlan, _ := plan.(createRecordDateRulePlan)
			if err := s.applyCreateRecordDateRules(ctx, access, &record, flow, datePlan, peersLocked); err != nil {
				return workitemmodel.Record{}, err
			}
			return record, nil
		},
	}
	hooks.PlanDeliverableAndSchedule.NormalizeCreateTaskTemplate = func(actor workitemmodel.Actor, selection *workitemmodel.CreateRecordTaskTemplateInput) (*workitemmodel.CreateRecordTaskTemplateInput, error) {
		return normalizeCreateRecordTaskTemplate(planningActorFromWorkItem(actor), selection)
	}
	hooks.PlanDeliverableAndSchedule.SelectCreateTaskTemplate = func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, configRevision int64, parent workitemmodel.Record, selection *workitemmodel.CreateRecordTaskTemplateInput) (workitemmodel.SelectedTaskTemplate, error) {
		ctx = bindCtx(ctx)
		access := s.hookAccess(ctx, tx, actor, projectID, admin, writing)
		tmpl, err := selectCreateRecordTaskTemplate(ctx, access, configRevision, parent, selection)
		if err != nil || tmpl == nil {
			return workitemmodel.SelectedTaskTemplate{}, err
		}
		holdsInitial := false
		if parent.HasNodeFlow {
			holdsInitial = len(tmpl.NodeDependencies) != 0
		}
		var selectorFieldID string
		if tmpl.CreateCondition != nil {
			selectorFieldID = tmpl.CreateCondition.FieldID
		}
		return workitemmodel.SelectedTaskTemplate{
			Template:         *tmpl,
			HoldsInitialNode: holdsInitial,
			SelectorFieldID:  selectorFieldID,
		}, nil
	}
	hooks.PlanDeliverableAndSchedule.ApplyCreateTaskTemplate = func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, configRevision int64, parent workitemmodel.Record, selected workitemmodel.SelectedTaskTemplate, options *workitemmodel.CreateRecordTaskTemplateInput) (*workitemmodel.CreatedTaskTemplateApplication, error) {
		tmpl, ok := selected.Template.(configmodel.TaskTemplate)
		if !ok {
			return nil, nil
		}
		ctx = bindCtx(ctx)
		access := s.hookAccess(ctx, tx, actor, projectID, admin, writing)
		input := createRecordTaskTemplateApplyInput(options)
		digest, err := taskTemplateRequestDigest(input)
		if err != nil {
			return nil, err
		}
		result, err := applyTaskTemplateInTransaction(ctx, access, parent, configRevision, tmpl, input, digest, true)
		if err != nil {
			return nil, err
		}
		taskIDs := make([]string, 0, len(result.Items))
		for _, task := range result.Items {
			taskIDs = append(taskIDs, task.ID)
		}
		return &workitemmodel.CreatedTaskTemplateApplication{TemplateID: tmpl.ID, TaskIDs: taskIDs}, nil
	}
	hooks.PlanDeliverableAndSchedule.CheckTaskTemplateReplayNodeAccess = func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, parentID, templateID string, requireUpdate bool) error {
		ctx = bindCtx(ctx)
		return checkTaskTemplateReplayNodeAccess(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), parentID, templateID, requireUpdate)
	}
	return hooks
}

// WorkItemPlanningHooks connects task insertion, deliverables and scheduling.
// Project samples use the stage and finish operations directly.
func (s *Service) WorkItemPlanningHooks() workitemtx.PlanningHooks {
	bindCtx := func(ctx context.Context) context.Context {
		return planningtx.WithWriter(ctx, s.Writer())
	}
	return workitemtx.PlanningHooks{
		ReadTransitionGates: ReadTransitionGatesTx,
		InsertTaskOnCreate: workitemtx.TaskOnCreateHooks{
			ValidateTaskOwnerNode: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, parent workitemmodel.Record, ownerNodeID string, requireExistingParent bool) error {
				ctx = bindCtx(ctx)
				return validateRecordTaskOwnerNode(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), parent, ownerNodeID, requireExistingParent)
			},
			InsertTask: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, task workitemmodel.Record, ownerID, ownerNodeID string, baseDurationWorkdays *int) error {
				ctx = bindCtx(ctx)
				access := s.hookAccess(ctx, tx, actor, projectID, admin, writing)
				if _, err := tx.ExecContext(ctx, `INSERT INTO tasks
					(tenant_id, project_id, id, owner_id, base_duration_workdays)
					VALUES ($1, $2, $3::uuid, $4::uuid, $5)`,
					access.tenantID(), projectID, task.ID,
					sql.NullString{String: ownerID, Valid: ownerID != ""}, baseDurationWorkdays); err != nil {
					return err
				}
				if ownerNodeID != "" {
					var due string
					if task.Schedule != nil {
						due = task.Schedule.DueDate
					}
					return saveRecordTaskNodeBinding(ctx, access, ownerID, task.ID, due, ownerNodeID)
				}
				return nil
			},
			AppendTaskNodeChanged: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, ownerID string, task workitemmodel.Record, previousNodeID, nodeID string) error {
				ctx = bindCtx(ctx)
				access := s.hookAccess(ctx, tx, actor, projectID, false, true)
				return appendRecordTaskNodeChanged(ctx, access, ownerID, task.ID, task.Revision, previousNodeID, nodeID)
			},
		},
		InsertNodePresetDependencies: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, flow configmodel.ProjectNodeFlow) error {
			ctx = bindCtx(ctx)
			return insertRecordNodePresets(ctx, tx, tenantID, projectID, recordID, flow)
		},
		CleanupDeletedRecordPlanData: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
			ctx = bindCtx(ctx)
			if _, err := tx.ExecContext(ctx, `DELETE FROM cross_project_node_start_jobs
				WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, tenantID, projectID, recordID); err != nil {
				return err
			}
			return deleteRecordPlanBaselinesForRecordTx(ctx, tx, tenantID, projectID, recordID)
		},
		PlanDeliverableAndSchedule: workitemtx.PlanDeliverableAndScheduleHooks{
			GenerateDeliverables: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource) error {
				ctx = bindCtx(ctx)
				return generateRecordPlanDeliverablesAtEpoch(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), deliverableSourceFromWorkItem(source), 0)
			},
			ValidateAutomationDeliverables: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource) error {
				ctx = bindCtx(ctx)
				remaining := source.DeliverableBudget
				if remaining == nil {
					budget := planningmodel.MaxGeneratedPlanDeliverables
					remaining = &budget
				}
				return validatePlanDeliverableGeneration(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), deliverableSourceFromWorkItem(source), remaining, true)
			},
			RequirePlanDeliverablesCompleted: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitemmodel.Record, nodeID string, taskDeliverables *configmodel.ProjectPlanDeliverables) error {
				ctx = bindCtx(ctx)
				_, err := checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, record.ID, nodeID, taskDeliverables, nil, false)
				return err
			},
			CheckTaskPlanDeliverablesCompleted: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, collectCause bool) (workitemmodel.AutomationCause, error) {
				ctx = bindCtx(ctx)
				cause, err := checkTaskPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, before.ID, before.TypeID, nil, collectCause)
				return workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			RequireDeliverableFieldPublication: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, configRevision int64, before workitemmodel.Record, changedIDs []string) error {
				ctx = bindCtx(ctx)
				return requireDeliverableFieldPublication(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), configRevision, before, changedIDs)
			},
			RequireRecordSchedulePublication: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, before workitemmodel.Record) error {
				ctx = bindCtx(ctx)
				return requireRecordSchedulePublication(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), before)
			},
			ValidateRecordMilestoneTaskDue: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, before workitemmodel.Record, due string) error {
				ctx = bindCtx(ctx)
				if before.OwnerID == "" || due == "" {
					return nil
				}
				return validateRecordMilestoneTaskDue(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), before.ID, due)
			},
			CheckRecordTransitionPredecessors: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, targetStatus string, collectCause bool) (workitemmodel.AutomationCause, error) {
				ctx = bindCtx(ctx)
				beforeCategory := recordStatusCategory(before.Workflow, before.Status)
				afterCategory := recordStatusCategory(before.Workflow, targetStatus)
				cause, err := checkRecordTransitionPredecessors(ctx, tx, tenantID, projectID, before.ID, before.PredecessorIDs, beforeCategory, afterCategory, collectCause)
				return workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			RecoverTrimmedReviewElement: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, deliverableID string) error {
				ctx = bindCtx(ctx)
				return recoverTrimmedRecordReviewElement(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), deliverableID)
			},
			WakePlanNodeStartsForCompletedTask: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, before, after workitemmodel.Record, collectCause, internal bool) error {
				ctx = bindCtx(ctx)
				if recordStatusCategory(before.Workflow, before.Status) == "done" || recordStatusCategory(after.Workflow, after.Status) != "done" {
					return nil
				}
				_, err := s.wakePlanNodeStartsWithEvidence(ctx, tx, planningActorFromWorkItem(actor), projectID, []string{after.ID}, collectCause, internal)
				return err
			},
			WakePlanNodeStarts: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, completedTaskIDs []string) ([]string, error) {
				ctx = bindCtx(ctx)
				return s.wakePlanNodeStartsWithEvidence(ctx, tx, planningActorFromWorkItem(actor), projectID, completedTaskIDs, false, false)
			},
			CheckTaskPredecessors: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, checkStart, checkFinish, collectCause bool) (workitemmodel.AutomationCause, error) {
				ctx = bindCtx(ctx)
				cause, err := checkTaskPredecessors(ctx, tx, tenantID, projectID, before.ID, before.PredecessorIDs, checkStart, checkFinish, collectCause)
				return workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			CheckPlanActivityPredecessors: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool) (workitemmodel.AutomationCause, error) {
				ctx = bindCtx(ctx)
				cause, err := checkPlanActivityPredecessorsWithLocalNodes(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, nil)
				return workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			CheckPlanActivityPredecessorsWithLocalNodes: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (workitemmodel.AutomationCause, error) {
				ctx = bindCtx(ctx)
				cause, err := checkPlanActivityPredecessorsWithLocalNodes(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, completedLocalNodes)
				return workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			LoadTaskDependencies: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]workitemmodel.TaskDependencyEdge, error) {
				ctx = bindCtx(ctx)
				deps, err := loadTaskDependencies(ctx, tx, tenantID, projectID, taskID)
				if err != nil {
					return nil, err
				}
				edges := make([]workitemmodel.TaskDependencyEdge, len(deps))
				for i, dep := range deps {
					edges[i] = workitemmodel.TaskDependencyEdge{PredecessorID: dep.PredecessorID, Kind: dep.Kind}
				}
				return edges, nil
			},
			CheckPlanDeliverablesCompleted: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitemmodel.Record, nodeID string, taskDeliverables *configmodel.ProjectPlanDeliverables, collectCause bool) (workitemmodel.AutomationCause, error) {
				ctx = bindCtx(ctx)
				cause, err := checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, record.ID, nodeID, taskDeliverables, nil, collectCause)
				return workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
			},
			RequireTaskPlanDeliverablesCompletedStatuses: func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, before workitemmodel.Record, plannedCategories map[string]string) error {
				ctx = bindCtx(ctx)
				_, err := checkTaskPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, before.ID, before.TypeID, plannedCategories, false)
				return err
			},
			ValidatePlanDeliverableGeneration: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource, remaining *int, checkAudience bool) error {
				ctx = bindCtx(ctx)
				return validatePlanDeliverableGeneration(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), deliverableSourceFromWorkItem(source), remaining, checkAudience)
			},
			GenerateDeliverablesAtEpoch: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.DeliverableSource, epoch int64) error {
				ctx = bindCtx(ctx)
				return generateRecordPlanDeliverablesAtEpoch(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), deliverableSourceFromWorkItem(source), epoch)
			},
			RecordHasPlanNodeDependencies: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
				ctx = bindCtx(ctx)
				return recordHasPlanNodeDependencies(ctx, tx, tenantID, projectID, recordID)
			},
			AdvanceRecordNodeStartsWithCauses: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, graph workitemmodel.RecordNodeGraph, state *workitemmodel.RecordNodeState, current map[string]int, now time.Time, collectCause bool) error {
				ctx = bindCtx(ctx)
				return advanceRecordNodeStartsWithCauses(ctx, tx, tenantID, projectID, recordID, graph, state, current, now, collectCause)
			},
			RecordPlanDraftPermissions: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, projectEditor, writing bool, record workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot) (bool, bool, error) {
				ctx = bindCtx(ctx)
				access := s.hookAccess(ctx, tx, actor, projectID, admin, writing)
				access.projectEditor = projectEditor
				return recordPlanDraftPermissions(ctx, access, record, flow)
			},
			HasVisibleRecordPlan: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin bool, configRevision int64, record workitemmodel.Record) (bool, error) {
				ctx = bindCtx(ctx)
				return hasVisibleRecordPlan(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, false), record, configRevision)
			},
			RequireRecordPlanLivePublication: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, projectEditor, writing bool, record workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot) error {
				ctx = bindCtx(ctx)
				access := s.hookAccess(ctx, tx, actor, projectID, admin, writing)
				access.projectEditor = projectEditor
				return requireRecordPlanLivePublication(ctx, access, record, flow)
			},
			TrimReviewElementDeliverableBinding: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) (event.ReviewFacts, error) {
				ctx = bindCtx(ctx)
				return trimReviewElementDeliverableBindingTx(ctx, tx, tenantID, projectID, deliverableID, attempt)
			},
			PrepareAddReviewElementDeliverable: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, source workitemmodel.Record, flowConfigRevision, workflowEpoch int64, node configmodel.ProjectWorkflowNode, elementKey string) (func(context.Context) (workitemtx.CreatedDeliverable, error), error) {
				ctx = bindCtx(ctx)
				return prepareAddReviewElementDeliverable(ctx, s.hookAccess(ctx, tx, actor, projectID, admin, writing), source, flowConfigRevision, workflowEpoch, node, elementKey)
			},
			ApplyCrossSpaceNodeSchedule: func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, record workitemmodel.Record, nodeID string, expectedPlanRevision int64, schedule *workitemmodel.Schedule, _ workitemtx.CrossSpaceEventAudit) error {
				ctx = bindCtx(ctx)
				access := s.hookAccess(ctx, tx, actor, projectID, false, true)
				settings, err := loadRecordPlanSettings(ctx, tx, access.tenantID(), projectID, record.ID)
				if err != nil {
					return err
				}
				if settings.Revision+1 != expectedPlanRevision {
					return conflict("stale_plan_revision", "项目排期已变更，请刷新后再编辑")
				}
				settings.NodeSchedules = slices.DeleteFunc(settings.NodeSchedules, func(entry RecordPlanNodeSchedule) bool { return entry.NodeID == nodeID })
				if schedule != nil {
					settings.NodeSchedules = append(settings.NodeSchedules, RecordPlanNodeSchedule{
						NodeID: nodeID,
						Schedule: planningbiz.Schedule{
							StartDate:       schedule.StartDate,
							DueDate:         schedule.DueDate,
							EstimateMinutes: schedule.EstimateMinutes,
						},
					})
				}
				settings, err = planningmodel.NormalizeRecordPlanSettings(settings)
				if err != nil {
					return err
				}
				settings.Revision++
				return insertRecordPlanRevision(ctx, access, record.ID, settings)
			},
		},
	}
}
