package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

type planActivityPatch struct {
	target   planningmodel.PlanActivityEndpoint
	set      []planningmodel.PlanActivityEdge
	remove   []planningmodel.PlanActivityEndpoint
	validate []planningmodel.PlanActivityEndpoint
}

func readPlanActivityPatch(input planningbiz.UpdateRecordPlanActivityDependenciesInput) (planActivityPatch, error) {
	if !input.Revision.Valid() {
		return planActivityPatch{}, planningbiz.Invalid("invalid_revision", "须提供目标工作项修订号")
	}
	if len(input.Set)+len(input.Remove) > 100 {
		return planActivityPatch{}, planningbiz.Invalid("invalid_plan_activity_dependency", "每次最多可修改 100 条流程节点依赖")
	}
	target, ok := planningmodel.ParseActivityEndpoint(input.TargetID)
	if !ok {
		return planActivityPatch{}, planningbiz.Invalid("invalid_plan_activity_dependency", "请选择计划表中的目标任务或流程节点")
	}
	patch := planActivityPatch{target: target, validate: []planningmodel.PlanActivityEndpoint{target}}
	seen := map[planningmodel.PlanActivityEndpoint]bool{target: true}
	add := func(id string) (planningmodel.PlanActivityEndpoint, error) {
		predecessor, ok := planningmodel.ParseActivityEndpoint(id)
		if !ok || seen[predecessor] || (target.NodeID == "" && predecessor.NodeID == "") {
			return planningmodel.PlanActivityEndpoint{}, planningbiz.Invalid("invalid_plan_activity_dependency", "依赖须涉及流程节点，前置项须有效、不可重复或指向自身")
		}
		seen[predecessor] = true
		patch.validate = append(patch.validate, predecessor)
		return predecessor, nil
	}
	for _, entry := range input.Set {
		if entry.Kind != taskDependencyFinishToFinish && entry.Kind != taskDependencyFinishToStart {
			return planActivityPatch{}, planningbiz.Invalid("invalid_plan_activity_dependency", "依赖须选择完成后开始或完成后完成")
		}
		predecessor, err := add(entry.PredecessorID)
		if err != nil {
			return planActivityPatch{}, err
		}
		if entry.Kind == taskDependencyFinishToStart && target.NodeID == "" && target.RecordID == predecessor.RecordID {
			return planActivityPatch{}, planningbiz.Invalid("invalid_plan_activity_dependency", "任务开始不可依赖自身流程节点完成")
		}
		patch.set = append(patch.set, planningmodel.PlanActivityEdge{Predecessor: predecessor, Kind: entry.Kind, ScheduleLinked: entry.ScheduleLinked})
	}
	for _, id := range input.Remove {
		predecessor, err := add(id)
		if err != nil {
			return planActivityPatch{}, err
		}
		patch.remove = append(patch.remove, predecessor)
	}
	return patch, nil
}

// UpdateRecordPlanActivityDependencies patches activity-level dependencies involving workflow nodes.
func (s *Service) UpdateRecordPlanActivityDependencies(ctx context.Context, actor planningbiz.Actor, projectID, rootID string, input planningbiz.UpdateRecordPlanActivityDependenciesInput) (planningbiz.RecordPlanActivityDependencyResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	patch, err := readPlanActivityPatch(input)
	if err != nil {
		return planningbiz.RecordPlanActivityDependencyResult{}, err
	}
	if !validWorkItemID(rootID) {
		return planningbiz.RecordPlanActivityDependencyResult{}, invisibleRecord()
	}
	var result planningbiz.RecordPlanActivityDependencyResult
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
		if err := requireRecordSchedulePublication(ctx, access, root); err != nil {
			return err
		}
		if err := access.requirePlanActivityEndpoints(ctx, rootID, patch.validate); err != nil {
			return err
		}
		target := root
		if patch.target.RecordID != rootID {
			target, err = findRecord(ctx, tx, actor.TenantID(), projectID, patch.target.RecordID)
			if err != nil {
				return err
			}
			if err := requireTaskDependencyUpdate(ctx, access, target); err != nil {
				return err
			}
			if err := requireRecordSchedulePublication(ctx, access, target); err != nil {
				return err
			}
		}
		if err := access.requirePlanActivityRevision(ctx, rootID, patch.target, input.Revision); err != nil {
			return err
		}
		if err := applyPlanActivityPatch(ctx, access, rootID, &target, patch); err != nil {
			return err
		}
		revision, err := access.planActivityRevision(ctx, rootID, patch.target)
		result = planningbiz.RecordPlanActivityDependencyResult{RecordID: target.ID, Revision: target.Revision, ActivityRevision: revision}
		return err
	})
	if err != nil {
		return planningbiz.RecordPlanActivityDependencyResult{}, err
	}
	return result, nil
}

func missingPlanActivityEndpoint() error {
	return planningbiz.Missing("plan_activity_dependency_endpoint_not_found", "任务或流程节点不存在，或无法在当前计划表中访问")
}

func (access planAccess) requirePlanActivityEndpoints(ctx context.Context, rootID string, endpoints []planningmodel.PlanActivityEndpoint) error {
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, rootID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return missingPlanActivityEndpoint()
	}
	var tasks []string
	var nodeRows []string
	for _, endpoint := range endpoints {
		if endpoint.NodeID == "" {
			tasks = append(tasks, endpoint.RecordID)
			continue
		}
		if endpoint.RecordID != rootID || !slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
			return node.ID == endpoint.NodeID
		}) {
			return missingPlanActivityEndpoint()
		}
		nodeRows = append(nodeRows, endpoint.ID())
	}
	if restricted := restrictedRecordPlanScheduleNodeIDs(flow, nodeRows); !access.admin && len(restricted) > 0 {
		root, err := lookupRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, rootID, !access.writing && !access.actor.IsApplication())
		if err != nil {
			return err
		}
		slices.Sort(restricted)
		for _, nodeID := range slices.Compact(restricted) {
			if err := validateRecordTaskOwnerNode(ctx, access, root, nodeID, false); err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) && domain.Code == "record_node_task_not_found" {
					return missingPlanActivityEndpoint()
				}
				return err
			}
		}
	}
	if len(tasks) == 0 {
		return nil
	}
	err = access.requirePlanTaskEndpoints(ctx, rootID, tasks)
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Code == "task_dependency_endpoint_not_found" {
		return missingPlanActivityEndpoint()
	}
	return err
}

func applyPlanActivityPatch(ctx context.Context, access planAccess, rootID string, target *workitemmodel.Record, patch planActivityPatch) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	_qRows, _qErr := tx.QueryContext(ctx, `SELECT predecessor_record_id, predecessor_node_id, kind, schedule_linked FROM record_plan_activity_dependencies
		WHERE (tenant_id,project_id,target_record_id,target_node_id)=($1,$2,$3,$4) AND root_record_id=$5`, actor.TenantID(), projectID, target.ID, patch.target.NodeID, rootID)
	current, err := scanRows(_qRows, _qErr, func(row scanner) (planningmodel.PlanActivityEdge, error) {
		var edge planningmodel.PlanActivityEdge
		err := row.Scan(&edge.Predecessor.RecordID, &edge.Predecessor.NodeID, &edge.Kind, &edge.ScheduleLinked)
		return edge, err
	})
	if err != nil {
		return err
	}
	byEndpoint := make(map[planningmodel.PlanActivityEndpoint]planningmodel.PlanActivityEdge, len(current))
	for _, edge := range current {
		byEndpoint[edge.Predecessor] = edge
	}
	var set, runtimeSet []planningmodel.PlanActivityEdge
	var added, remove []planningmodel.PlanActivityEndpoint
	var enablesScheduling bool
	for _, edge := range patch.set {
		previous, exists := byEndpoint[edge.Predecessor]
		if edge.ScheduleLinked == nil {
			edge.ScheduleLinked = previous.ScheduleLinked
		}
		if previous.Kind == edge.Kind && scheduleLinkEnabled(edge.ScheduleLinked) == scheduleLinkEnabled(previous.ScheduleLinked) {
			continue
		}
		if !exists {
			added = append(added, edge.Predecessor)
		} else if !scheduleLinkEnabled(previous.ScheduleLinked) && scheduleLinkEnabled(edge.ScheduleLinked) {
			enablesScheduling = true
		}
		if previous.Kind != edge.Kind {
			runtimeSet = append(runtimeSet, edge)
		}
		set = append(set, edge)
	}
	for _, endpoint := range patch.remove {
		if _, exists := byEndpoint[endpoint]; exists {
			remove = append(remove, endpoint)
		}
	}
	if len(set)+len(remove) == 0 {
		return nil
	}
	if len(added) != 0 || enablesScheduling {
		cycle, err := access.growPlanDependencies(ctx, patch.target, added)
		if err != nil {
			return err
		}
		if cycle {
			return conflict("plan_activity_dependency_cycle", "计划表依赖不能形成循环")
		}
	}
	if err := validatePlanActivityBoundaries(ctx, tx, actor.TenantID(), projectID, target.ID, statusCategory(target.Workflow, target.Status), patch.target.NodeID, runtimeSet); err != nil {
		return err
	}
	if err := writePlanActivityDependencyRows(ctx, tx, actor.TenantID(), projectID, rootID, patch.target, set, remove); err != nil {
		return err
	}
	if err := bumpPlanDependencyRevision(ctx, access, target); err != nil {
		return err
	}
	if err := access.appendRecordEvent(ctx, *target, "work_item.plan_activity_dependencies_updated",
		map[string]any{"setCount": len(set), "removeCount": len(remove), "recordRevision": target.Revision}); err != nil {
		return err
	}
	if len(runtimeSet)+len(remove) != 0 {
		if patch.target.NodeID != "" {
			if err := reconcileRecordNodeStartAttempts(ctx, access, target.ID, true); err != nil {
				return err
			}
		}
		return refreshPlanDependencyRevisionAfterDeliverables(ctx, access, target)
	}
	return nil
}

func refreshPlanDependencyRevisionAfterDeliverables(ctx context.Context, access planAccess, target *workitemmodel.Record) error {
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	changed, err := pipeline.ReconcileDeliverableAutomaticNodesTx(ctx, access.tx, workItemActor(access.actor), access.projectID, target.ID)
	if err != nil || len(changed) == 0 {
		return err
	}
	return access.tx.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, target.ID).Scan(&target.Revision)
}

func writePlanActivityDependencyRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target planningmodel.PlanActivityEndpoint,
	set []planningmodel.PlanActivityEdge, remove []planningmodel.PlanActivityEndpoint,
) error {
	for _, endpoint := range remove {
		if _, err := tx.ExecContext(ctx, `DELETE FROM record_plan_activity_dependencies
			WHERE (tenant_id,project_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id,root_record_id)
			=($1,$2,$3,$4,$5,$6,$7)`, tenantID, projectID, target.RecordID, target.NodeID, endpoint.RecordID, endpoint.NodeID, rootID); err != nil {
			return err
		}
	}
	for _, edge := range set {
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
			(tenant_id,project_id,root_record_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id,kind,schedule_linked)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (tenant_id,project_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id)
			DO UPDATE SET kind=EXCLUDED.kind, schedule_linked=EXCLUDED.schedule_linked`, tenantID, projectID, rootID, target.RecordID, target.NodeID,
			edge.Predecessor.RecordID, edge.Predecessor.NodeID, edge.Kind, scheduleLinkEnabled(edge.ScheduleLinked)); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanActivityBoundaries(ctx context.Context, tx *sql.Tx, tenantID, projectID, targetID, targetCategory, nodeID string, set []planningmodel.PlanActivityEdge) error {
	if len(set) == 0 {
		return nil
	}
	started, completed := targetCategory != "todo", targetCategory == "done"
	if nodeID != "" {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT a.snapshot->>'state' FROM record_node_attempts a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.current_node_id)=($1,$2,$3,$4)), '')`,
			tenantID, projectID, targetID, nodeID).Scan(&state)
		if err != nil {
			return err
		}
		started, completed = state == workitemmodel.NodeActive || state == workitemmodel.NodeCompleted, state == workitemmodel.NodeCompleted
	}
	for _, edge := range set {
		if !completed && (!started || edge.Kind != taskDependencyFinishToStart) {
			continue
		}
		predecessor := edge.Predecessor
		done, err := planActivityRecordDone(ctx, tx, tenantID, projectID, predecessor.RecordID, predecessor.NodeID)
		if err != nil {
			return err
		}
		if !done {
			return conflict("plan_activity_dependency_predecessor_incomplete", "前置项未完成，无法为已越过相应阶段的计划项设定依赖")
		}
	}
	return nil
}

func bumpPlanDependencyRevision(ctx context.Context, access planAccess, target *workitemmodel.Record) error {
	recordWriter, err := access.requireWorkItemCommands()
	if err != nil {
		return err
	}
	target.Revision, err = recordWriter.BumpRecordRevisionTx(ctx, access.tx, access.tenantID(), access.projectID, target.ID, target.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	return err
}

// growPlanDependencies authorizes new edges, or an edge that starts to move
// dates, inside one project and reports whether the new edges close a cycle. The
// caller has already checked that the actor may update the target and can see
// both ends. The check reads the complete graph, so a cycle can tell a member
// that a path exists through rows that they cannot see, but not which rows.
// Applications may only change edges that exist.
func (access planAccess) growPlanDependencies(ctx context.Context, target planningmodel.PlanActivityEndpoint, added []planningmodel.PlanActivityEndpoint) (bool, error) {
	if access.actor.IsApplication() {
		return false, planningmodel.PlanTopologyAuthorityRequired()
	}
	if len(added) == 0 {
		return false, nil
	}
	if err := lockPlanDependencyGraph(ctx, access.tx, access.tenantID()); err != nil {
		return false, err
	}
	return planDependencyPathExists(ctx, access.tx, access.tenantID(), access.projectID, target, access.projectID, added, nil)
}

// lockPlanDependencyGraph serializes new edges of one tenant, so that two of
// them cannot close a cycle together.
func lockPlanDependencyGraph(ctx context.Context, tx *sql.Tx, tenantID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261126, hashtext($1))`, tenantID)
	return err
}

func planDependencyCycle(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target planningmodel.PlanActivityEndpoint, added []planningmodel.PlanActivityEndpoint) (bool, error) {
	return planDependencyCycleAcrossProjects(ctx, tx, tenantID, projectID, target, projectID, added)
}

func crossProjectPlanDependencyCycle(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint,
	predecessorProjectID string, predecessor planningmodel.PlanActivityEndpoint,
) (bool, error) {
	return planDependencyCycleAcrossProjects(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, []planningmodel.PlanActivityEndpoint{predecessor})
}

func planDependencyCycleAcrossProjects(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint,
	predecessorProjectID string, added []planningmodel.PlanActivityEndpoint,
) (bool, error) {
	if len(added) == 0 {
		return false, nil
	}
	if err := requirePlanTopology(ctx, tx, tenantID); err != nil {
		return false, err
	}
	if err := lockPlanDependencyGraph(ctx, tx, tenantID); err != nil {
		return false, err
	}
	return planDependencyCycleProjected(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, added, nil)
}

func planDependencyCycleProjected(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint,
	predecessorProjectID string, added []planningmodel.PlanActivityEndpoint, projected []planningmodel.ProjectedPlanDependency,
) (bool, error) {
	if len(added) == 0 {
		return false, nil
	}
	if err := requirePlanTopology(ctx, tx, tenantID); err != nil {
		return false, err
	}
	return planDependencyPathExists(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, added, projected)
}

// planDependencyPathExists reports whether the target can already be reached
// from one of the new predecessors in the complete graph of the tenant.
func planDependencyPathExists(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planningmodel.PlanActivityEndpoint,
	predecessorProjectID string, added []planningmodel.PlanActivityEndpoint, projected []planningmodel.ProjectedPlanDependency,
) (bool, error) {
	if projected == nil {
		projected = []planningmodel.ProjectedPlanDependency{}
	}
	changes, err := json.Marshal(projected)
	if err != nil {
		return false, err
	}
	recordIDs, nodeIDs := make([]string, 0, len(added)), make([]string, 0, len(added))
	for _, endpoint := range added {
		recordIDs = append(recordIDs, endpoint.RecordID)
		nodeIDs = append(nodeIDs, endpoint.NodeID)
	}
	var cycle bool
	err = tx.QueryRowContext(ctx, `WITH RECURSIVE projected AS (
		SELECT * FROM jsonb_to_recordset($8::jsonb) AS edge(target_record uuid, target_node text,
			predecessor_record uuid, predecessor_node text, remove boolean)
	), reachable(project_id, record_id, node_id) AS (
		SELECT $5::text, entry.record_id, entry.node_id FROM unnest($6::uuid[], $7::text[]) entry(record_id, node_id)
		UNION
		SELECT step.project_id, step.record_id, step.node_id FROM reachable prior
		CROSS JOIN LATERAL (
			SELECT d.project_id, d.predecessor_id AS record_id, '' AS node_id FROM task_dependencies d
			WHERE prior.node_id='' AND (d.tenant_id,d.project_id,d.task_id)=($1,prior.project_id,prior.record_id)
			AND NOT (d.project_id=$2 AND EXISTS (SELECT 1 FROM projected p WHERE p.remove AND
				(p.target_record,p.target_node,p.predecessor_record,p.predecessor_node)=(d.task_id,'',d.predecessor_id,'')))
			UNION ALL
			SELECT d.project_id, d.predecessor_record_id, d.predecessor_node_id FROM record_plan_activity_dependencies d
			WHERE (d.tenant_id,d.project_id,d.target_record_id,d.target_node_id)=($1,prior.project_id,prior.record_id,prior.node_id)
			AND NOT (d.project_id=$2 AND EXISTS (SELECT 1 FROM projected p WHERE p.remove AND
				(p.target_record,p.target_node,p.predecessor_record,p.predecessor_node)=
				(d.target_record_id,d.target_node_id,d.predecessor_record_id,d.predecessor_node_id)))
			UNION ALL
			SELECT $2, p.predecessor_record, p.predecessor_node FROM projected p
			WHERE NOT p.remove AND ($2,p.target_record,p.target_node)=(prior.project_id,prior.record_id,prior.node_id)
			UNION ALL
			SELECT d.predecessor_project_id, d.predecessor_record_id, d.predecessor_node_id FROM cross_project_plan_dependencies d
			WHERE (d.tenant_id,d.target_project_id,d.target_record_id,d.target_node_id)=($1,prior.project_id,prior.record_id,prior.node_id)
			UNION ALL
			SELECT r.project_id, r.id, CASE WHEN prior.node_id='' THEN entry->>'id' ELSE entry->>'from' END
			FROM records r JOIN project_record_flows f
			ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN prior.node_id=''
				THEN f.snapshot#>'{nodeFlow,nodes}' ELSE f.snapshot#>'{nodeFlow,edges}' END) AS entry
			WHERE (r.tenant_id,r.project_id,r.id)=($1,prior.project_id,prior.record_id) AND (prior.node_id='' OR entry->>'to'=prior.node_id)
		) step
		WHERE (prior.project_id,prior.record_id,prior.node_id)<>($2,$3,$4)
	) SELECT EXISTS (SELECT 1 FROM reachable WHERE (project_id,record_id,node_id)=($2,$3,$4))`,
		tenantID, targetProjectID, target.RecordID, target.NodeID, predecessorProjectID, recordIDs, nodeIDs, string(changes)).Scan(&cycle)
	return cycle, err
}

func projectPlanActivityDependencies(ctx context.Context, access planAccess, rootID string, rows []planningbiz.RecordPlanRow) error {
	if !slices.ContainsFunc(rows, func(row planningbiz.RecordPlanRow) bool { return row.Kind == "node" }) {
		return nil
	}
	indexes := make(map[planningmodel.PlanActivityEndpoint]int)
	ids := []string{rootID}
	for index, row := range rows {
		switch row.Kind {
		case "task":
			if row.RecordID != rootID {
				ids = append(ids, row.RecordID)
			}
			rows[index].CanEditActivityDependencies = row.CanEditTaskDependencies
		case "node":
			if !access.admin && !row.NodeScheduleVisible {
				continue
			}
		default:
			continue
		}
		indexes[planningmodel.PlanActivityEndpoint{RecordID: row.RecordID, NodeID: row.NodeID}] = index
	}
	type projectedEdge struct {
		target planningmodel.PlanActivityEndpoint
		planningmodel.PlanActivityEdge
	}
	_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind, schedule_linked
		FROM record_plan_activity_dependencies WHERE (tenant_id,project_id,root_record_id)=($1,$2,$3)
		AND target_record_id=ANY($4::uuid[]) AND predecessor_record_id=ANY($4::uuid[])
		ORDER BY predecessor_record_id, predecessor_node_id`, access.tenantID(), access.projectID, rootID, ids)
	edges, err := scanRows(_qRows, _qErr, func(row scanner) (projectedEdge, error) {
		var edge projectedEdge
		err := row.Scan(&edge.target.RecordID, &edge.target.NodeID, &edge.Predecessor.RecordID, &edge.Predecessor.NodeID, &edge.Kind, &edge.ScheduleLinked)
		return edge, err
	})
	if err != nil {
		return err
	}
	for _, edge := range edges {
		index, targetVisible := indexes[edge.target]
		if _, predecessorVisible := indexes[edge.Predecessor]; targetVisible && predecessorVisible {
			rows[index].ActivityDependencies = append(rows[index].ActivityDependencies,
				planningbiz.PlanActivityDependency{PredecessorID: edge.Predecessor.ID(), Kind: edge.Kind, ScheduleLinked: edge.ScheduleLinked})
		}
	}
	return nil
}
