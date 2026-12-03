package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

type CrossProjectPlanEndpoint struct {
	ProjectID    string `json:"projectId"`
	RootRecordID string `json:"rootRecordId"`
	ActivityID   string `json:"activityId"`
}

type CrossProjectPlanDependency struct {
	ID             string                   `json:"id"`
	Target         CrossProjectPlanEndpoint `json:"target"`
	Predecessor    CrossProjectPlanEndpoint `json:"predecessor"`
	Kind           string                   `json:"kind"`
	ScheduleLinked bool                     `json:"scheduleLinked"`
}

type UpdateCrossProjectPlanDependencyInput struct {
	TargetID       string                   `json:"targetId"`
	Predecessor    CrossProjectPlanEndpoint `json:"predecessor"`
	Revision       PlanActivityRevision     `json:"revision"`
	Kind           string                   `json:"kind,omitempty"`
	Remove         bool                     `json:"remove,omitempty"`
	ScheduleLinked *bool                    `json:"scheduleLinked,omitempty"`
}

func (s *Store) UpdateCrossProjectPlanDependency(ctx context.Context, actor Principal, projectID, rootID string, input UpdateCrossProjectPlanDependencyInput) (RecordPlanActivityDependencyResult, error) {
	target, predecessor, err := parseCrossProjectPlanDependencyInput(projectID, rootID, input)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	defer tx.Rollback()
	if err := lockCrossSpaceLinkProjects(ctx, tx, actor, projectID, input.Predecessor.ProjectID); err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDependencyMissing(err)
	}
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDependencyMissing(err)
	}
	if err := access.requirePlanMutationReadScope(ctx); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	targetRecord, err := writableCrossProjectPlanEndpoint(ctx, tx, actor, projectID, rootID, target)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDependencyMissing(err)
	}
	if _, err := writableCrossProjectPlanEndpoint(ctx, tx, actor, input.Predecessor.ProjectID, input.Predecessor.RootRecordID, predecessor); err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDependencyMissing(err)
	}
	if err := access.requirePlanActivityRevision(ctx, rootID, target, input.Revision); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	if err := applyCrossProjectPlanDependency(ctx, tx, actor, projectID, rootID, &targetRecord, target, predecessor, input); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	revision, err := access.planActivityRevision(ctx, rootID, target)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	return RecordPlanActivityDependencyResult{RecordID: targetRecord.ID, Revision: targetRecord.Revision, ActivityRevision: revision}, nil
}

func parseCrossProjectPlanDependencyInput(projectID, rootID string, input UpdateCrossProjectPlanDependencyInput) (planActivityEndpoint, planActivityEndpoint, error) {
	if !input.Revision.Valid() {
		return planActivityEndpoint{}, planActivityEndpoint{}, invalid("invalid_revision", "须提供目标工作项修订号")
	}
	target, targetValid := parsePlanActivityEndpoint(input.TargetID)
	predecessor, predecessorValid := parsePlanActivityEndpoint(input.Predecessor.ActivityID)
	if !targetValid || !predecessorValid || projectID == input.Predecessor.ProjectID ||
		!configIdentifier.MatchString(projectID) || !ValidWorkItemID(rootID) ||
		!configIdentifier.MatchString(input.Predecessor.ProjectID) || !ValidWorkItemID(input.Predecessor.RootRecordID) {
		return planActivityEndpoint{}, planActivityEndpoint{}, invalid("invalid_cross_project_plan_dependency", "请选择两个项目中有效的计划活动和根工作项")
	}
	if input.Remove {
		if input.Kind != "" || input.ScheduleLinked != nil {
			return planActivityEndpoint{}, planActivityEndpoint{}, invalid("invalid_cross_project_plan_dependency", "移除跨项目依赖时不能指定依赖类型或排期联动")
		}
		return target, predecessor, nil
	}
	if input.Kind != taskDependencyFinishToFinish && input.Kind != taskDependencyFinishToStart {
		return planActivityEndpoint{}, planActivityEndpoint{}, invalid("invalid_cross_project_plan_dependency", "跨项目依赖须为完成后开始或完成后完成")
	}
	return target, predecessor, nil
}

func missingCrossProjectPlanDependency() error {
	return missing("cross_project_plan_dependency_not_found", "跨项目依赖的计划活动不存在或无法访问")
}

func maskCrossProjectPlanDependencyMissing(err error) error {
	var domain *Error
	if errors.As(err, &domain) && domain.Status == 404 {
		return missingCrossProjectPlanDependency()
	}
	return err
}

func writableCrossProjectPlanEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, projectID, rootID string, endpoint planActivityEndpoint) (Record, error) {
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return Record{}, err
	}
	if err := requireCrossProjectPlanEndpoint(ctx, access, rootID, endpoint); err != nil {
		return Record{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, rootID)
	if err != nil {
		return Record{}, err
	}
	if err := requireTaskDependencyUpdate(ctx, access, root); err != nil {
		return Record{}, err
	}
	if rootID == endpoint.recordID {
		return root, nil
	}
	record, err := findRecord(ctx, tx, actor.TenantID, projectID, endpoint.recordID)
	if err != nil {
		return Record{}, err
	}
	return record, requireTaskDependencyUpdate(ctx, access, record)
}

func applyCrossProjectPlanDependency(ctx context.Context, tx *sql.Tx, actor Principal, projectID, rootID string, targetRecord *Record, target, predecessor planActivityEndpoint, input UpdateCrossProjectPlanDependencyInput) error {
	var id, previousKind, storedTargetRoot, storedPredecessorRoot string
	var previousScheduleLinked bool
	err := tx.QueryRowContext(ctx, `SELECT id::text, kind, target_root_record_id, predecessor_root_record_id, schedule_linked
		FROM cross_project_plan_dependencies
		WHERE (tenant_id,target_project_id,target_record_id,target_node_id,predecessor_project_id,predecessor_record_id,predecessor_node_id)
		=($1,$2,$3,$4,$5,$6,$7)`, actor.TenantID, projectID, target.recordID, target.nodeID,
		input.Predecessor.ProjectID, predecessor.recordID, predecessor.nodeID).Scan(&id, &previousKind, &storedTargetRoot, &storedPredecessorRoot, &previousScheduleLinked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	scoped := id != "" && storedTargetRoot == rootID && storedPredecessorRoot == input.Predecessor.RootRecordID
	// Removal is idempotent within the two requested plan roots.
	if input.Remove && !scoped {
		return nil
	}
	scheduleLinked := previousScheduleLinked
	if input.ScheduleLinked != nil {
		scheduleLinked = *input.ScheduleLinked
	}
	if !input.Remove && (!scoped || !previousScheduleLinked && scheduleLinked) {
		graph, err := authorizePlanTopology(ctx, tx, actor, true)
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
		_, err = tx.ExecContext(ctx, `DELETE FROM cross_project_plan_dependencies WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id)
	} else {
		err = setCrossProjectPlanDependency(ctx, tx, actor.TenantID, projectID, rootID, *targetRecord, target, predecessor, id, input, kindChanged, scheduleLinked)
	}
	if err != nil {
		return err
	}
	if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, targetRecord); err != nil {
		return err
	}
	if err := appendEvent(ctx, tx, actor, projectID, "work_item.cross_project_plan_dependency_updated", recordResource(*targetRecord),
		map[string]string{"operation": operation, "kind": kind}); err != nil {
		return err
	}
	if kindChanged {
		if target.nodeID != "" && (previousKind == taskDependencyFinishToStart || kind == taskDependencyFinishToStart) {
			if err := reconcileRecordNodeStartAttempts(ctx, tx, actor, projectID, target.recordID, true); err != nil {
				return err
			}
		}
		return refreshPlanDependencyRevisionAfterDeliverables(ctx, tx, actor, projectID, targetRecord)
	}
	return nil
}

func setCrossProjectPlanDependency(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, targetRecord Record, target, predecessor planActivityEndpoint, id string, input UpdateCrossProjectPlanDependencyInput, kindChanged, scheduleLinked bool) error {
	predecessorProjectID := input.Predecessor.ProjectID
	if kindChanged {
		passed, err := crossProjectPlanBoundaryPassed(ctx, tx, tenantID, projectID, targetRecord, target, input.Kind)
		if err != nil {
			return err
		}
		if passed {
			done, err := planActivityRecordDone(ctx, tx, tenantID, predecessorProjectID, predecessor.recordID, predecessor.nodeID)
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
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, tenantID, uuid.NewString(), projectID, rootID, target.recordID, target.nodeID,
		predecessorProjectID, input.Predecessor.RootRecordID, predecessor.recordID, predecessor.nodeID, input.Kind, scheduleLinked)
	return err
}

func crossProjectPlanBoundaryPassed(ctx context.Context, tx *sql.Tx, tenantID, projectID string, targetRecord Record, target planActivityEndpoint, kind string) (bool, error) {
	if target.nodeID != "" {
		var passed bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts
			WHERE (tenant_id,project_id,record_id,current_node_id)=($1,$2,$3,$4)
				AND (snapshot->>'state'='completed' OR ($5 AND snapshot->>'state'='active')))`,
			tenantID, projectID, target.recordID, target.nodeID, kind == taskDependencyFinishToStart).Scan(&passed)
		return passed, err
	}
	category := statusCategory(targetRecord.Workflow, targetRecord.Status)
	return category == "done" || (category != "todo" && kind == taskDependencyFinishToStart), nil
}
