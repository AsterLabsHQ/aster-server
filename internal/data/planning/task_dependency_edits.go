package planning

import (
	"context"
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const (
	taskDependencyFinishToStart  = planningmodel.TaskDependencyFinishToStart
	taskDependencyFinishToFinish = planningmodel.TaskDependencyFinishToFinish
)

func scheduleLinkEnabled(value *bool) bool {
	return planningmodel.ScheduleLinkEnabled(value)
}

func loadTaskDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]planningbiz.TaskDependency, error) {
	_qRows, _qErr := tx.QueryContext(ctx, `SELECT predecessor_id, kind, schedule_linked FROM task_dependencies
		WHERE (tenant_id, project_id, task_id)=($1,$2,$3) ORDER BY predecessor_id`, tenantID, projectID, taskID)
	return scanRows(_qRows, _qErr, func(row scanner) (planningbiz.TaskDependency, error) {
		var dependency planningbiz.TaskDependency
		err := row.Scan(&dependency.PredecessorID, &dependency.Kind, &dependency.ScheduleLinked)
		return dependency, err
	})
}

// UpdateRecordPlanTaskDependencies patches a task's task-level dependencies within one plan tree.
func (s *Service) UpdateRecordPlanTaskDependencies(ctx context.Context, actor planningbiz.Actor, projectID, rootID, taskID string, input planningbiz.UpdateRecordPlanTaskDependenciesInput) (planningbiz.RecordPlanTaskDependencyResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	endpoints, err := taskDependencyEditEndpoints(taskID, input)
	if err != nil {
		return planningbiz.RecordPlanTaskDependencyResult{}, err
	}
	var result planningbiz.RecordPlanTaskDependencyResult
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		access, err := s.loadPlanWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requirePlanMutationReadScope(ctx); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID(), projectID, rootID)
		if err != nil {
			return err
		}
		if err := requireTaskDependencyUpdate(ctx, access, root); err != nil {
			return err
		}
		if err := requirePinnedRecordPlanLivePublication(ctx, access, root); err != nil {
			return err
		}
		if err := access.requirePlanTaskEndpoints(ctx, rootID, endpoints); err != nil {
			return err
		}
		target := root
		if taskID != rootID {
			target, err = findRecord(ctx, tx, actor.TenantID(), projectID, taskID)
			if err != nil {
				return err
			}
			if err := requireTaskDependencyUpdate(ctx, access, target); err != nil {
				return err
			}
		}
		if err := access.requirePlanActivityRevision(ctx, rootID, planningmodel.PlanActivityEndpoint{RecordID: target.ID}, input.Revision); err != nil {
			return err
		}
		if err := applyTaskDependencyEdits(ctx, access, &target, input); err != nil {
			return err
		}
		revision, err := access.planActivityRevision(ctx, rootID, planningmodel.PlanActivityEndpoint{RecordID: target.ID})
		result = planningbiz.RecordPlanTaskDependencyResult{TaskID: target.ID, Revision: target.Revision, ActivityRevision: revision}
		return err
	})
	if err != nil {
		return planningbiz.RecordPlanTaskDependencyResult{}, err
	}
	return result, nil
}

func taskDependencyEditEndpoints(taskID string, input planningbiz.UpdateRecordPlanTaskDependenciesInput) ([]string, error) {
	if !input.Revision.Valid() {
		return nil, planningbiz.Invalid("invalid_revision", "须提供有效的任务修订号")
	}
	if !validWorkItemID(taskID) {
		return nil, planningbiz.Invalid("invalid_task_dependency", "须提供有效的任务 ID")
	}
	if len(input.Set)+len(input.Remove) > 100 {
		return nil, planningbiz.Invalid("invalid_task_dependency", "每次最多可修改 100 条任务依赖")
	}
	endpoints := []string{taskID}
	seen := map[string]bool{taskID: true}
	add := func(id string) error {
		if !validWorkItemID(id) || seen[id] {
			return planningbiz.Invalid("invalid_task_dependency", "前置任务 ID 须有效、不可重复且不能指向任务本身")
		}
		seen[id] = true
		endpoints = append(endpoints, id)
		return nil
	}
	for _, dependency := range input.Set {
		if dependency.Kind != taskDependencyFinishToStart && dependency.Kind != taskDependencyFinishToFinish {
			return nil, planningbiz.Invalid("invalid_task_dependency", "任务依赖类型须为完成后开始或完成后完成")
		}
		if err := add(dependency.PredecessorID); err != nil {
			return nil, err
		}
	}
	for _, id := range input.Remove {
		if err := add(id); err != nil {
			return nil, err
		}
	}
	return endpoints, nil
}

func requireTaskDependencyUpdate(ctx context.Context, access planAccess, record workitemmodel.Record) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	return action.requireUpdate(ctx, access, record, true)
}

func missingTaskDependencyEndpoint() error {
	return planningbiz.Missing("task_dependency_endpoint_not_found", "任务不存在或无法在当前计划表中访问")
}

const planTaskEndpointAncestrySQL = `WITH RECURSIVE ancestry(endpoint, id) AS (
	SELECT id, id FROM tasks WHERE (tenant_id, project_id)=($1,$2) AND id=ANY($4::uuid[])
	UNION
	SELECT ancestry.endpoint, t.owner_id FROM ancestry
	JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=($1,$2,ancestry.id)
	WHERE ancestry.id<>$3 AND t.owner_id IS NOT NULL
)`

func (access planAccess) readablePlanTaskEndpoints(ctx context.Context, rootID string, endpoints []string) (map[string]bool, error) {
	if len(endpoints) == 0 {
		return nil, nil
	}
	_qRows, _qErr := access.tx.QueryContext(ctx, planTaskEndpointAncestrySQL+`, ancestor_ids AS (
		SELECT DISTINCT id FROM ancestry WHERE id<>$3
	), visible_ancestors AS MATERIALIZED (
		SELECT r.id FROM ancestor_ids needed
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,needed.id)
		WHERE r.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
	)
	SELECT a.endpoint FROM ancestry a LEFT JOIN visible_ancestors visible ON visible.id=a.id
	GROUP BY a.endpoint HAVING bool_or(a.id=$3) AND bool_and(a.id=$3 OR visible.id IS NOT NULL)`, access.actor.TenantID(), access.projectID, rootID, endpoints, access.memberID(), access.admin)
	admitted, err := scanRows(_qRows, _qErr, func(row scanner) (string, error) {
		var endpoint string
		err := row.Scan(&endpoint)
		return endpoint, err
	})
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(admitted))
	for _, endpoint := range admitted {
		readable[endpoint] = true
	}
	return readable, nil
}

func (access planAccess) requirePlanTaskEndpoints(ctx context.Context, rootID string, endpoints []string) error {
	type ancestor struct{ endpoint, id string }
	_qRows, _qErr := access.tx.QueryContext(ctx, planTaskEndpointAncestrySQL+` SELECT endpoint, id FROM ancestry`, access.actor.TenantID(), access.projectID, rootID, endpoints)
	ancestors, err := scanRows(_qRows, _qErr, func(row scanner) (ancestor, error) {
		var link ancestor
		err := row.Scan(&link.endpoint, &link.id)
		return link, err
	})
	if err != nil {
		return err
	}
	var rooted int
	ids := make([]string, 0, len(endpoints))
	seen := make(map[string]bool)
	for _, link := range ancestors {
		if link.id == rootID {
			rooted++
		} else if !seen[link.id] {
			seen[link.id] = true
			ids = append(ids, link.id)
		}
	}
	if rooted != len(endpoints) {
		return missingTaskDependencyEndpoint()
	}
	return access.requirePlanTaskAncestorsVisible(ctx, ids)
}

func (access planAccess) requirePlanTaskAncestorsVisible(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	const visible = ` FROM records r WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])
		AND r.archived_at IS NULL AND `
	args := []any{access.actor.TenantID(), access.projectID, ids, access.memberID(), access.admin}
	if access.writing && !access.admin && !access.actor.IsApplication() {
		_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT DISTINCT group_id FROM records r
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			CROSS JOIN LATERAL unnest(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`) group_ids(group_id)
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, args[:3]...)
		groups, err := scanRows(_qRows, _qErr, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return err
		}
	}
	var count int
	if err := access.tx.QueryRowContext(ctx, `SELECT count(*)`+visible+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted), args...).Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return missingTaskDependencyEndpoint()
	}
	return nil
}

func applyTaskDependencyEdits(ctx context.Context, access planAccess, target *workitemmodel.Record, input planningbiz.UpdateRecordPlanTaskDependenciesInput) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	current, err := loadTaskDependencies(ctx, tx, actor.TenantID(), projectID, target.ID)
	if err != nil {
		return err
	}
	byID := indexBy(current, func(edge planningbiz.TaskDependency) string { return edge.PredecessorID })
	set := make([]planningbiz.TaskDependency, 0, len(input.Set))
	var runtimeSet []planningbiz.TaskDependency
	var added, remove []string
	var enablesScheduling bool
	for _, edge := range input.Set {
		existing := byID[edge.PredecessorID]
		if edge.ScheduleLinked == nil {
			edge.ScheduleLinked = existing.ScheduleLinked
		}
		if edge.Kind == existing.Kind && scheduleLinkEnabled(edge.ScheduleLinked) == scheduleLinkEnabled(existing.ScheduleLinked) {
			continue
		}
		if existing.Kind == "" {
			added = append(added, edge.PredecessorID)
		} else if !scheduleLinkEnabled(existing.ScheduleLinked) && scheduleLinkEnabled(edge.ScheduleLinked) {
			enablesScheduling = true
		}
		if edge.Kind != existing.Kind {
			runtimeSet = append(runtimeSet, edge)
		}
		set = append(set, edge)
	}
	for _, id := range input.Remove {
		if _, exists := byID[id]; exists {
			remove = append(remove, id)
		}
	}
	if len(set)+len(remove) == 0 {
		return nil
	}
	if err := requireRecordSchedulePublication(ctx, access, *target); err != nil {
		return err
	}
	if len(added) != 0 || enablesScheduling {
		graph, err := authorizePlanTopology(ctx, tx, actor, true)
		if err != nil {
			return err
		}
		if len(added) != 0 {
			if err := preventTaskDependencyCycles(graph, tx, actor.TenantID(), projectID, target.ID, added); err != nil {
				return err
			}
		}
	}
	if err := validateTaskDependencyBoundaries(ctx, tx, actor.TenantID(), projectID, statusCategory(target.Workflow, target.Status), runtimeSet); err != nil {
		return err
	}
	if err := writeTaskDependencyRows(ctx, tx, actor.TenantID(), projectID, target.ID, set, remove); err != nil {
		return err
	}
	if err := bumpPlanDependencyRevision(ctx, access, target); err != nil {
		return err
	}
	if err := access.appendRecordEvent(ctx, *target, "work_item.task_dependencies_updated",
		map[string]any{"setCount": len(set), "removeCount": len(remove), "recordRevision": target.Revision}); err != nil {
		return err
	}
	if len(runtimeSet)+len(remove) != 0 {
		return refreshPlanDependencyRevisionAfterDeliverables(ctx, access, target)
	}
	return nil
}

func writeTaskDependencyRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID string, set []planningbiz.TaskDependency, remove []string) error {
	if len(remove) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_dependencies
			WHERE (tenant_id,project_id,task_id)=($1,$2,$3) AND predecessor_id=ANY($4::uuid[])`, tenantID, projectID, targetID, remove); err != nil {
			return err
		}
	}
	for _, edge := range set {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_dependencies(tenant_id,project_id,task_id,predecessor_id,kind,schedule_linked)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (tenant_id,project_id,task_id,predecessor_id)
			DO UPDATE SET kind=EXCLUDED.kind, schedule_linked=EXCLUDED.schedule_linked`,
			tenantID, projectID, targetID, edge.PredecessorID, edge.Kind, scheduleLinkEnabled(edge.ScheduleLinked)); err != nil {
			return err
		}
	}
	return nil
}

func preventTaskDependencyCycles(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string, added []string) error {
	endpoints := make([]planningmodel.PlanActivityEndpoint, 0, len(added))
	for _, predecessor := range added {
		endpoints = append(endpoints, planningmodel.PlanActivityEndpoint{RecordID: predecessor})
	}
	cycle, err := planDependencyCycle(ctx, tx, tenantID, projectID, planningmodel.PlanActivityEndpoint{RecordID: taskID}, endpoints)
	if err == nil && cycle {
		return conflict("task_dependency_cycle", "任务依赖不能形成循环")
	}
	return err
}

func validateTaskDependencyBoundaries(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetCategory string, set []planningbiz.TaskDependency) error {
	var ids []string
	for _, edge := range set {
		if targetCategory == "done" || (targetCategory != "todo" && edge.Kind == taskDependencyFinishToStart) {
			ids = append(ids, edge.PredecessorID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var incomplete bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND r.terminated_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
			WHERE status_definition->>'id'=r.status AND status_definition->>'category'='done'
		))`, tenantID, projectID, ids).Scan(&incomplete)
	if err == nil && incomplete {
		return conflict("task_dependency_predecessor_incomplete", "前置任务未完成，无法为已越过相应阶段的任务设定此依赖")
	}
	return err
}
