package planning

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/platform/errs"
)

// UpdateCrossProjectPlanDependency sets or removes a cross-project dependency between two plan activities.
func (s *Service) UpdateCrossProjectPlanDependency(ctx context.Context, actor Actor, projectID, rootID string, input UpdateCrossProjectPlanDependencyInput) (RecordPlanActivityDependencyResult, error) {
	ctx = planningcontract.WithWriter(ctx, s.Writer())
	target, predecessor, err := parseCrossProjectPlanDependencyInput(projectID, rootID, input)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	var result RecordPlanActivityDependencyResult
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockCrossSpaceLinkProjects(ctx, tx, actor, projectID, input.Predecessor.ProjectID); err != nil {
			return maskCrossProjectPlanDependencyMissing(err)
		}
		access, err := s.loadPlanWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return maskCrossProjectPlanDependencyMissing(err)
		}
		if err := access.requirePlanMutationReadScope(ctx); err != nil {
			return err
		}
		targetRecord, err := s.writableCrossProjectPlanEndpoint(ctx, tx, actor, projectID, rootID, target)
		if err != nil {
			return maskCrossProjectPlanDependencyMissing(err)
		}
		if _, err := s.writableCrossProjectPlanEndpoint(ctx, tx, actor, input.Predecessor.ProjectID, input.Predecessor.RootRecordID, predecessor); err != nil {
			return maskCrossProjectPlanDependencyMissing(err)
		}
		if err := access.requirePlanActivityRevision(ctx, rootID, target, input.Revision); err != nil {
			return err
		}
		if err := applyCrossProjectPlanDependency(ctx, access, rootID, &targetRecord, target, predecessor, input); err != nil {
			return err
		}
		revision, err := access.planActivityRevision(ctx, rootID, target)
		if err != nil {
			return err
		}
		result = RecordPlanActivityDependencyResult{RecordID: targetRecord.ID, Revision: targetRecord.Revision, ActivityRevision: revision}
		return nil
	})
	return result, err
}

func parseCrossProjectPlanDependencyInput(projectID, rootID string, input UpdateCrossProjectPlanDependencyInput) (planningcontract.PlanActivityEndpoint, planningcontract.PlanActivityEndpoint, error) {
	if !input.Revision.Valid() {
		return planningcontract.PlanActivityEndpoint{}, planningcontract.PlanActivityEndpoint{}, invalid("invalid_revision", "须提供目标工作项修订号")
	}
	target, targetValid := planningcontract.ParseActivityEndpoint(input.TargetID)
	predecessor, predecessorValid := planningcontract.ParseActivityEndpoint(input.Predecessor.ActivityID)
	if !targetValid || !predecessorValid || projectID == input.Predecessor.ProjectID ||
		!configIdentifier.MatchString(projectID) || !validWorkItemID(rootID) ||
		!configIdentifier.MatchString(input.Predecessor.ProjectID) || !validWorkItemID(input.Predecessor.RootRecordID) {
		return planningcontract.PlanActivityEndpoint{}, planningcontract.PlanActivityEndpoint{}, invalid("invalid_cross_project_plan_dependency", "请选择两个项目中有效的计划活动和根工作项")
	}
	if input.Remove {
		if input.Kind != "" || input.ScheduleLinked != nil {
			return planningcontract.PlanActivityEndpoint{}, planningcontract.PlanActivityEndpoint{}, invalid("invalid_cross_project_plan_dependency", "移除跨项目依赖时不能指定依赖类型或排期联动")
		}
		return target, predecessor, nil
	}
	if input.Kind != planningcontract.TaskDependencyFinishToFinish && input.Kind != planningcontract.TaskDependencyFinishToStart {
		return planningcontract.PlanActivityEndpoint{}, planningcontract.PlanActivityEndpoint{}, invalid("invalid_cross_project_plan_dependency", "跨项目依赖须为完成后开始或完成后完成")
	}
	return target, predecessor, nil
}

func maskCrossProjectPlanDependencyMissing(err error) error {
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Status == 404 {
		return missingCrossProjectPlanDependency()
	}
	return err
}

func (s *Service) writableCrossProjectPlanEndpoint(ctx context.Context, tx *sql.Tx, actor Actor, projectID, rootID string, endpoint planningcontract.PlanActivityEndpoint) (workitemcontract.Record, error) {
	access, err := s.loadPlanWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return workitemcontract.Record{}, err
	}
	if err := requireCrossProjectPlanEndpoint(ctx, access, rootID, endpoint); err != nil {
		return workitemcontract.Record{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID(), projectID, rootID)
	if err != nil {
		return workitemcontract.Record{}, err
	}
	if err := requireTaskDependencyUpdate(ctx, access, root); err != nil {
		return workitemcontract.Record{}, err
	}
	if rootID == endpoint.RecordID {
		return root, nil
	}
	record, err := findRecord(ctx, tx, actor.TenantID(), projectID, endpoint.RecordID)
	if err != nil {
		return workitemcontract.Record{}, err
	}
	return record, requireTaskDependencyUpdate(ctx, access, record)
}

func applyCrossProjectPlanDependency(ctx context.Context, access planAccess, rootID string, targetRecord *workitemcontract.Record, target, predecessor planningcontract.PlanActivityEndpoint, input UpdateCrossProjectPlanDependencyInput) error {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	var id, previousKind, storedTargetRoot, storedPredecessorRoot string
	var previousScheduleLinked bool
	err := tx.QueryRowContext(ctx, `SELECT id::text, kind, target_root_record_id, predecessor_root_record_id, schedule_linked
		FROM cross_project_plan_dependencies
		WHERE (tenant_id,target_project_id,target_record_id,target_node_id,predecessor_project_id,predecessor_record_id,predecessor_node_id)
		=($1,$2,$3,$4,$5,$6,$7)`, tenantID, projectID, target.RecordID, target.NodeID,
		input.Predecessor.ProjectID, predecessor.RecordID, predecessor.NodeID).Scan(&id, &previousKind, &storedTargetRoot, &storedPredecessorRoot, &previousScheduleLinked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	scoped := id != "" && storedTargetRoot == rootID && storedPredecessorRoot == input.Predecessor.RootRecordID
	if input.Remove && !scoped {
		return nil
	}
	scheduleLinked := previousScheduleLinked
	if input.ScheduleLinked != nil {
		scheduleLinked = *input.ScheduleLinked
	}
	if !input.Remove && (!scoped || !previousScheduleLinked && scheduleLinked) {
		graph, err := authorizePlanTopology(ctx, tx, access.actor, true)
		if err != nil {
			return err
		}
		ctx = graph
		if id != "" && !scoped {
			return missingCrossProjectPlanDependency()
		}
	}
	kindChanged := previousKind != input.Kind
	if !input.Remove && !kindChanged && previousScheduleLinked == scheduleLinked {
		return nil
	}
	operation := "set"
	kind := input.Kind
	if input.Remove {
		operation, kind = "remove", previousKind
		_, err = tx.ExecContext(ctx, `DELETE FROM cross_project_plan_dependencies WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	} else {
		err = setCrossProjectPlanDependency(ctx, tx, tenantID, projectID, rootID, *targetRecord, target, predecessor, id, input, kindChanged, scheduleLinked)
	}
	if err != nil {
		return err
	}
	if err := bumpPlanDependencyRevision(ctx, access, targetRecord); err != nil {
		return err
	}
	if err := access.appendRecordEvent(ctx, *targetRecord, planningcontract.CrossProjectPlanDependencyUpdatedEvent,
		map[string]string{"operation": operation, "kind": kind}); err != nil {
		return err
	}
	if kindChanged {
		if target.NodeID != "" && (previousKind == planningcontract.TaskDependencyFinishToStart || kind == planningcontract.TaskDependencyFinishToStart) {
			if err := reconcileRecordNodeStartAttempts(ctx, access, target.RecordID, true); err != nil {
				return err
			}
		}
		return refreshPlanDependencyRevisionAfterDeliverables(ctx, access, targetRecord)
	}
	return nil
}

func setCrossProjectPlanDependency(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, targetRecord workitemcontract.Record, target, predecessor planningcontract.PlanActivityEndpoint, id string, input UpdateCrossProjectPlanDependencyInput, kindChanged, scheduleLinked bool) error {
	predecessorProjectID := input.Predecessor.ProjectID
	if kindChanged {
		passed, err := crossProjectPlanBoundaryPassed(ctx, tx, tenantID, projectID, targetRecord, target, input.Kind)
		if err != nil {
			return err
		}
		if passed {
			done, err := planActivityRecordDone(ctx, tx, tenantID, predecessorProjectID, predecessor.RecordID, predecessor.NodeID)
			if err != nil {
				return err
			}
			if !done {
				return conflict("plan_activity_dependency_predecessor_incomplete", "前置项未完成，无法为已越过相应阶段的计划项设定依赖")
			}
		}
	}
	if id != "" {
		_, err := tx.ExecContext(ctx, `UPDATE cross_project_plan_dependencies SET kind=$3, schedule_linked=$4 WHERE tenant_id=$1 AND id=$2`,
			tenantID, id, input.Kind, scheduleLinked)
		return err
	}
	cycle, err := crossProjectPlanDependencyCycle(ctx, tx, tenantID, projectID, target, predecessorProjectID, predecessor)
	if err != nil {
		return err
	}
	if cycle {
		return conflict("cross_project_plan_dependency_cycle", "跨项目计划依赖不能形成循环")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_project_plan_dependencies
		(tenant_id,id,target_project_id,target_root_record_id,target_record_id,target_node_id,
		 predecessor_project_id,predecessor_root_record_id,predecessor_record_id,predecessor_node_id,kind,schedule_linked)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, tenantID, uuid.NewString(), projectID, rootID, target.RecordID, target.NodeID,
		predecessorProjectID, input.Predecessor.RootRecordID, predecessor.RecordID, predecessor.NodeID, input.Kind, scheduleLinked)
	return err
}

func crossProjectPlanBoundaryPassed(ctx context.Context, tx *sql.Tx, tenantID, projectID string, targetRecord workitemcontract.Record, target planningcontract.PlanActivityEndpoint, kind string) (bool, error) {
	if target.NodeID != "" {
		var passed bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts
			WHERE (tenant_id,project_id,record_id,current_node_id)=($1,$2,$3,$4)
				AND (snapshot->>'state'='completed' OR ($5 AND snapshot->>'state'='active')))`,
			tenantID, projectID, target.RecordID, target.NodeID, kind == planningcontract.TaskDependencyFinishToStart).Scan(&passed)
		return passed, err
	}
	category := statusCategory(targetRecord.Workflow, targetRecord.Status)
	return category == "done" || (category != "todo" && kind == planningcontract.TaskDependencyFinishToStart), nil
}
