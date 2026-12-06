package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type PlanActivityDependency struct {
	PredecessorID  string `json:"predecessorId"`
	Kind           string `json:"kind"`
	ScheduleLinked *bool  `json:"scheduleLinked,omitempty"`
}

type UpdateRecordPlanActivityDependenciesInput struct {
	Revision PlanActivityRevision     `json:"revision"`
	TargetID string                   `json:"targetId"`
	Set      []PlanActivityDependency `json:"set,omitempty"`
	Remove   []string                 `json:"remove,omitempty"`
}

type RecordPlanActivityDependencyResult struct {
	RecordID         string               `json:"recordId"`
	Revision         int64                `json:"-"`
	ActivityRevision PlanActivityRevision `json:"revision"`
}

type planActivityEndpoint struct {
	recordID string
	nodeID   string
}

func (endpoint planActivityEndpoint) id() string {
	if endpoint.nodeID != "" {
		return "node:" + endpoint.recordID + ":" + endpoint.nodeID
	}
	return recordPlanRowID(endpoint.recordID)
}

func parsePlanActivityEndpoint(id string) (planActivityEndpoint, bool) {
	if recordID, ok := strings.CutPrefix(id, "record:"); ok && ValidWorkItemID(recordID) {
		return planActivityEndpoint{recordID: recordID}, true
	}
	if payload, ok := strings.CutPrefix(id, "node:"); ok {
		recordID, nodeID, found := strings.Cut(payload, ":")
		if found && ValidWorkItemID(recordID) && configIdentifier.MatchString(nodeID) {
			return planActivityEndpoint{recordID: recordID, nodeID: nodeID}, true
		}
	}
	return planActivityEndpoint{}, false
}

type planActivityEdge struct {
	predecessor    planActivityEndpoint
	kind           string
	scheduleLinked *bool
}

type planActivityPatch struct {
	target   planActivityEndpoint
	set      []planActivityEdge
	remove   []planActivityEndpoint
	validate []planActivityEndpoint
}

func readPlanActivityPatch(input UpdateRecordPlanActivityDependenciesInput) (planActivityPatch, error) {
	if !input.Revision.Valid() {
		return planActivityPatch{}, invalid("invalid_revision", "须提供目标工作项修订号")
	}
	if len(input.Set)+len(input.Remove) > 100 {
		return planActivityPatch{}, invalid("invalid_plan_activity_dependency", "每次最多可修改 100 条流程节点依赖")
	}
	target, ok := parsePlanActivityEndpoint(input.TargetID)
	if !ok {
		return planActivityPatch{}, invalid("invalid_plan_activity_dependency", "请选择计划表中的目标任务或流程节点")
	}
	patch := planActivityPatch{target: target, validate: []planActivityEndpoint{target}}
	seen := map[planActivityEndpoint]bool{target: true}
	add := func(id string) (planActivityEndpoint, error) {
		predecessor, ok := parsePlanActivityEndpoint(id)
		if !ok || seen[predecessor] || (target.nodeID == "" && predecessor.nodeID == "") {
			return planActivityEndpoint{}, invalid("invalid_plan_activity_dependency", "依赖须涉及流程节点，前置项须有效、不可重复或指向自身")
		}
		seen[predecessor] = true
		patch.validate = append(patch.validate, predecessor)
		return predecessor, nil
	}
	for _, entry := range input.Set {
		if entry.Kind != taskDependencyFinishToFinish && entry.Kind != taskDependencyFinishToStart {
			return planActivityPatch{}, invalid("invalid_plan_activity_dependency", "依赖须选择完成后开始或完成后完成")
		}
		predecessor, err := add(entry.PredecessorID)
		if err != nil {
			return planActivityPatch{}, err
		}
		if entry.Kind == taskDependencyFinishToStart && target.nodeID == "" && target.recordID == predecessor.recordID {
			return planActivityPatch{}, invalid("invalid_plan_activity_dependency", "任务开始不可依赖自身流程节点完成")
		}
		patch.set = append(patch.set, planActivityEdge{predecessor: predecessor, kind: entry.Kind, scheduleLinked: entry.ScheduleLinked})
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

func (s *Store) UpdateRecordPlanActivityDependencies(ctx context.Context, actor Principal, projectID, rootID string, input UpdateRecordPlanActivityDependenciesInput) (RecordPlanActivityDependencyResult, error) {
	ctx = s.withNotificationWriter(ctx)
	patch, err := readPlanActivityPatch(input)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	if !ValidWorkItemID(rootID) {
		return RecordPlanActivityDependencyResult{}, invisibleRecord()
	}
	var result RecordPlanActivityDependencyResult
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requirePlanMutationReadScope(ctx); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID, projectID, rootID)
		if err != nil {
			return err
		}
		if err := requireTaskDependencyUpdate(ctx, access, root); err != nil {
			return err
		}
		if err := requirePinnedRecordPlanLivePublication(ctx, access, root); err != nil {
			return err
		}
		if err := access.requirePlanActivityEndpoints(ctx, rootID, patch.validate); err != nil {
			return err
		}
		target := root
		if patch.target.recordID != rootID {
			target, err = findRecord(ctx, tx, actor.TenantID, projectID, patch.target.recordID)
			if err != nil {
				return err
			}
			if err := requireTaskDependencyUpdate(ctx, access, target); err != nil {
				return err
			}
		}
		if err := access.requirePlanActivityRevision(ctx, rootID, patch.target, input.Revision); err != nil {
			return err
		}
		if err := applyPlanActivityPatch(ctx, tx, actor, projectID, rootID, &target, patch); err != nil {
			return err
		}
		revision, err := access.planActivityRevision(ctx, rootID, patch.target)
		result = RecordPlanActivityDependencyResult{RecordID: target.ID, Revision: target.Revision, ActivityRevision: revision}
		return err
	})
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	return result, nil
}

func missingPlanActivityEndpoint() error {
	return missing("plan_activity_dependency_endpoint_not_found", "任务或流程节点不存在，或无法在当前计划表中访问")
}

func (access recordAccess) requirePlanActivityEndpoints(ctx context.Context, rootID string, endpoints []planActivityEndpoint) error {
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, rootID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return missingPlanActivityEndpoint()
	}
	var tasks []string
	var nodeRows []string
	for _, endpoint := range endpoints {
		if endpoint.nodeID == "" {
			tasks = append(tasks, endpoint.recordID)
			continue
		}
		if endpoint.recordID != rootID || !slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
			return node.ID == endpoint.nodeID
		}) {
			return missingPlanActivityEndpoint()
		}
		nodeRows = append(nodeRows, endpoint.id())
	}
	if restricted := restrictedRecordPlanScheduleNodeIDs(flow, nodeRows); !access.admin && len(restricted) > 0 {
		root, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, rootID)
		if err != nil {
			return err
		}
		snapshot := recordPlanScheduleSnapshot{root: root}
		if err := snapshot.requireAutoContainmentAccess(ctx, access, restricted); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "record_plan_schedule_incomplete_scope" {
				return missingPlanActivityEndpoint()
			}
			return err
		}
	}
	if len(tasks) == 0 {
		return nil
	}
	err = access.requirePlanTaskEndpoints(ctx, rootID, tasks)
	var domain *Error
	if errors.As(err, &domain) && domain.Code == "task_dependency_endpoint_not_found" {
		return missingPlanActivityEndpoint()
	}
	return err
}

func applyPlanActivityPatch(ctx context.Context, tx *sql.Tx, actor Principal, projectID, rootID string, target *Record, patch planActivityPatch) error {
	current, err := queryRows(ctx, tx, func(row scanner) (planActivityEdge, error) {
		var edge planActivityEdge
		err := row.Scan(&edge.predecessor.recordID, &edge.predecessor.nodeID, &edge.kind, &edge.scheduleLinked)
		return edge, err
	}, `SELECT predecessor_record_id, predecessor_node_id, kind, schedule_linked FROM record_plan_activity_dependencies
		WHERE (tenant_id,project_id,target_record_id,target_node_id)=($1,$2,$3,$4) AND root_record_id=$5`,
		actor.TenantID, projectID, target.ID, patch.target.nodeID, rootID)
	if err != nil {
		return err
	}
	byEndpoint := make(map[planActivityEndpoint]planActivityEdge, len(current))
	for _, edge := range current {
		byEndpoint[edge.predecessor] = edge
	}
	var set, runtimeSet []planActivityEdge
	var added, remove []planActivityEndpoint
	var enablesScheduling bool
	for _, edge := range patch.set {
		previous, exists := byEndpoint[edge.predecessor]
		if edge.scheduleLinked == nil {
			edge.scheduleLinked = previous.scheduleLinked
		}
		if previous.kind == edge.kind && scheduleLinkEnabled(edge.scheduleLinked) == scheduleLinkEnabled(previous.scheduleLinked) {
			continue
		}
		if !exists {
			added = append(added, edge.predecessor)
		} else if !scheduleLinkEnabled(previous.scheduleLinked) && scheduleLinkEnabled(edge.scheduleLinked) {
			enablesScheduling = true
		}
		if previous.kind != edge.kind {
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
		graph, err := authorizePlanTopology(ctx, tx, actor, true)
		if err != nil {
			return err
		}
		if len(added) != 0 {
			cycle, err := planDependencyCycle(graph, tx, actor.TenantID, projectID, patch.target, added)
			if err != nil {
				return err
			}
			if cycle {
				return conflict("plan_activity_dependency_cycle", "计划表依赖不能形成循环")
			}
		}
	}
	if err := validatePlanActivityBoundaries(ctx, tx, actor.TenantID, projectID, *target, patch.target.nodeID, runtimeSet); err != nil {
		return err
	}
	if err := writePlanActivityDependencyRows(ctx, tx, actor.TenantID, projectID, rootID, patch.target, set, remove); err != nil {
		return err
	}
	if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, target); err != nil {
		return err
	}
	if err := appendEvent(ctx, tx, actor, projectID, "work_item.plan_activity_dependencies_updated", recordResource(*target),
		map[string]any{"setCount": len(set), "removeCount": len(remove), "recordRevision": target.Revision}); err != nil {
		return err
	}
	if len(runtimeSet)+len(remove) != 0 {
		if patch.target.nodeID != "" {
			if err := reconcileRecordNodeStartAttempts(ctx, tx, actor, projectID, target.ID, true); err != nil {
				return err
			}
		}
		return refreshPlanDependencyRevisionAfterDeliverables(ctx, tx, actor, projectID, target)
	}
	return nil
}

func refreshPlanDependencyRevisionAfterDeliverables(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, target *Record) error {
	changed, err := reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, target.ID)
	if err != nil || len(changed) == 0 {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		actor.TenantID, projectID, target.ID).Scan(&target.Revision)
}

func writePlanActivityDependencyRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target planActivityEndpoint,
	set []planActivityEdge, remove []planActivityEndpoint) error {
	for _, endpoint := range remove {
		if _, err := tx.ExecContext(ctx, `DELETE FROM record_plan_activity_dependencies
			WHERE (tenant_id,project_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id,root_record_id)
			=($1,$2,$3,$4,$5,$6,$7)`, tenantID, projectID, target.recordID, target.nodeID, endpoint.recordID, endpoint.nodeID, rootID); err != nil {
			return err
		}
	}
	for _, edge := range set {
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
			(tenant_id,project_id,root_record_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id,kind,schedule_linked)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (tenant_id,project_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id)
			DO UPDATE SET kind=EXCLUDED.kind, schedule_linked=EXCLUDED.schedule_linked`, tenantID, projectID, rootID, target.recordID, target.nodeID,
			edge.predecessor.recordID, edge.predecessor.nodeID, edge.kind, scheduleLinkEnabled(edge.scheduleLinked)); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanActivityBoundaries(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target Record, nodeID string, set []planActivityEdge) error {
	if len(set) == 0 {
		return nil
	}
	category := statusCategory(target.Workflow, target.Status)
	started, completed := category != "todo", category == "done"
	if nodeID != "" {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT a.snapshot->>'state' FROM record_node_attempts a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.current_node_id)=($1,$2,$3,$4)), '')`,
			tenantID, projectID, target.ID, nodeID).Scan(&state)
		if err != nil {
			return err
		}
		started, completed = state == nodeActive || state == nodeCompleted, state == nodeCompleted
	}
	for _, edge := range set {
		if !completed && (!started || edge.kind != taskDependencyFinishToStart) {
			continue
		}
		predecessor := edge.predecessor
		completed, err := planActivityRecordDone(ctx, tx, tenantID, projectID, predecessor.recordID, predecessor.nodeID)
		if err != nil {
			return err
		}
		if !completed {
			return conflict("plan_activity_dependency_predecessor_incomplete", "前置项未完成，无法为已越过相应阶段的计划项设定依赖")
		}
	}
	return nil
}

func bumpPlanDependencyRevision(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target *Record) error {
	err := tx.QueryRowContext(ctx, `UPDATE records SET revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) RETURNING revision`, tenantID, projectID, target.ID, target.Revision).Scan(&target.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	return err
}

func planDependencyCycle(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target planActivityEndpoint, added []planActivityEndpoint) (bool, error) {
	return planDependencyCycleAcrossProjects(ctx, tx, tenantID, projectID, target, projectID, added)
}

func crossProjectPlanDependencyCycle(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planActivityEndpoint,
	predecessorProjectID string, predecessor planActivityEndpoint) (bool, error) {
	return planDependencyCycleAcrossProjects(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, []planActivityEndpoint{predecessor})
}

func planDependencyCycleAcrossProjects(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planActivityEndpoint,
	predecessorProjectID string, added []planActivityEndpoint) (bool, error) {
	if len(added) == 0 {
		return false, nil
	}
	if err := requirePlanTopology(ctx, tx, tenantID); err != nil {
		return false, err
	}
	// Writers already hold every affected project lock. Serialize additions
	// across their shared tenant graph before reading any reachability edges.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261126, hashtext($1))`, tenantID); err != nil {
		return false, err
	}
	return planDependencyCycleProjected(ctx, tx, tenantID, targetProjectID, target, predecessorProjectID, added, nil)
}

type projectedPlanDependency struct {
	TargetRecord      string `json:"target_record"`
	TargetNode        string `json:"target_node"`
	PredecessorRecord string `json:"predecessor_record"`
	PredecessorNode   string `json:"predecessor_node"`
	Remove            bool   `json:"remove"`
}

func planDependencyCycleProjected(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string, target planActivityEndpoint,
	predecessorProjectID string, added []planActivityEndpoint, projected []projectedPlanDependency) (bool, error) {
	if len(added) == 0 {
		return false, nil
	}
	if err := requirePlanTopology(ctx, tx, tenantID); err != nil {
		return false, err
	}
	if projected == nil {
		projected = []projectedPlanDependency{}
	}
	changes, err := json.Marshal(projected)
	if err != nil {
		return false, err
	}
	recordIDs, nodeIDs := make([]string, 0, len(added)), make([]string, 0, len(added))
	for _, endpoint := range added {
		recordIDs = append(recordIDs, endpoint.recordID)
		nodeIDs = append(nodeIDs, endpoint.nodeID)
	}
	// A cycle exists when a new predecessor already reaches the target. The
	// recursive walk stops there, so removing another edge of this target cannot
	// affect the result. Its inherited edges and hidden rows remain in the graph.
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
		tenantID, targetProjectID, target.recordID, target.nodeID, predecessorProjectID, recordIDs, nodeIDs, string(changes)).Scan(&cycle)
	return cycle, err
}

func projectPlanActivityDependencies(ctx context.Context, access recordAccess, rootID string, rows []RecordPlanRow) error {
	if !slices.ContainsFunc(rows, func(row RecordPlanRow) bool { return row.Kind == "node" }) {
		return nil
	}
	indexes := make(map[planActivityEndpoint]int)
	ids := []string{rootID}
	for index, row := range rows {
		switch row.Kind {
		case "task":
			if row.RecordID != rootID {
				ids = append(ids, row.RecordID)
			}
			rows[index].CanEditActivityDependencies = row.CanEditTaskDependencies
		case "node":
			if !access.admin && !row.nodeScheduleVisible {
				continue
			}
		default:
			continue
		}
		indexes[planActivityEndpoint{recordID: row.RecordID, nodeID: row.NodeID}] = index
	}
	type projectedEdge struct {
		target planActivityEndpoint
		planActivityEdge
	}
	edges, err := queryRows(ctx, access.tx, func(row scanner) (projectedEdge, error) {
		var edge projectedEdge
		err := row.Scan(&edge.target.recordID, &edge.target.nodeID, &edge.predecessor.recordID, &edge.predecessor.nodeID, &edge.kind, &edge.scheduleLinked)
		return edge, err
	}, `SELECT target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind, schedule_linked
		FROM record_plan_activity_dependencies WHERE (tenant_id,project_id,root_record_id)=($1,$2,$3)
		AND target_record_id=ANY($4::uuid[]) AND predecessor_record_id=ANY($4::uuid[])
		ORDER BY predecessor_record_id, predecessor_node_id`, access.actor.TenantID, access.projectID, rootID, ids)
	if err != nil {
		return err
	}
	for _, edge := range edges {
		index, targetVisible := indexes[edge.target]
		if _, predecessorVisible := indexes[edge.predecessor]; targetVisible && predecessorVisible {
			rows[index].ActivityDependencies = append(rows[index].ActivityDependencies,
				PlanActivityDependency{PredecessorID: edge.predecessor.id(), Kind: edge.kind, ScheduleLinked: edge.scheduleLinked})
		}
	}
	return nil
}
