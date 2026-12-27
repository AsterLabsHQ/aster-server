package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// ReadTransitionGatesTx binds the planning checks used during target discovery
// to facts in the caller's snapshot. Previews neither publish nor collect causes.
func ReadTransitionGatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids []string,
	flows map[string]workitemmodel.RecordFlowSnapshot,
) (workitemtx.PlanDeliverableAndScheduleHooks, error) {
	var hooks workitemtx.PlanDeliverableAndScheduleHooks
	edges, err := readTargetDependencies(ctx, tx, tenantID, projectID, ids)
	if err != nil {
		return hooks, err
	}
	deliverables, err := readTargetDeliverables(ctx, tx, tenantID, projectID, ids, flows)
	if err != nil {
		return hooks, err
	}
	hooks.CheckRecordTransitionPredecessors = func(_ context.Context, _ *sql.Tx, _, _ string, record workitemmodel.Record, status string, _ bool) (workitemmodel.AutomationCause, error) {
		start, finish := transitionChecks(recordStatusCategory(record.Workflow, record.Status), recordStatusCategory(record.Workflow, status))
		if err := edges[record.ID].checkTask(record, start, finish); err != nil {
			return workitemmodel.AutomationCause{}, err
		}
		return workitemmodel.AutomationCause{}, edges[record.ID].checkActivity("", start, finish, nil)
	}
	hooks.CheckTaskPredecessors = func(_ context.Context, _ *sql.Tx, _, _ string, record workitemmodel.Record, start, finish, _ bool) (workitemmodel.AutomationCause, error) {
		return workitemmodel.AutomationCause{}, edges[record.ID].checkTask(record, start, finish)
	}
	hooks.CheckPlanActivityPredecessors = func(_ context.Context, _ *sql.Tx, _, _, id, node string, start, finish, _ bool) (workitemmodel.AutomationCause, error) {
		return workitemmodel.AutomationCause{}, edges[id].checkActivity(node, start, finish, nil)
	}
	hooks.CheckPlanActivityPredecessorsWithLocalNodes = func(_ context.Context, _ *sql.Tx, _, _, id, node string, start, finish, _ bool, completed []string) (workitemmodel.AutomationCause, error) {
		return workitemmodel.AutomationCause{}, edges[id].checkActivity(node, start, finish, completed)
	}
	hooks.CheckTaskPlanDeliverablesCompleted = func(_ context.Context, _ *sql.Tx, _, _ string, record workitemmodel.Record, _ bool) (workitemmodel.AutomationCause, error) {
		return workitemmodel.AutomationCause{}, deliverables[deliverableKey{RecordID: record.ID}].err
	}
	hooks.RequirePlanDeliverablesCompleted = func(_ context.Context, _ *sql.Tx, _, _ string, record workitemmodel.Record, node string, _ *configmodel.ProjectPlanDeliverables) error {
		return deliverables[deliverableKey{RecordID: record.ID, NodeID: node}].err
	}
	hooks.AdvanceRecordNodeStartsWithCauses = func(_ context.Context, _ *sql.Tx, _, _, id string, graph workitemmodel.RecordNodeGraph,
		state *workitemmodel.RecordNodeState, current map[string]int, now time.Time, _ bool) error {
		advanceNodeStarts(graph, state, current, now, edges[id].starts)
		return nil
	}
	return hooks, nil
}

type targetDependency struct {
	kind, node, localNode string
	done, found           bool
}

type targetDependencies struct {
	tasks, activities []targetDependency
	starts            []startDependency
}

func (d targetDependency) applies(start, finish bool) bool {
	return start && d.kind == taskDependencyFinishToStart || finish && d.kind == taskDependencyFinishToFinish
}

func (edges targetDependencies) checkTask(record workitemmodel.Record, start, finish bool) error {
	if len(record.PredecessorIDs) == 0 {
		return nil
	}
	for _, task := range edges.tasks {
		if task.applies(start, finish) {
			if !task.found {
				return invisibleRecord()
			}
			if !task.done {
				return incompleteTaskDependency(task.kind)
			}
		}
	}
	return nil
}

func (edges targetDependencies) checkActivity(node string, start, finish bool, completed []string) error {
	for _, edge := range edges.activities {
		if node != edge.node || !edge.applies(start, finish) {
			continue
		}
		done := edge.done
		if completed != nil && edge.localNode != "" {
			done = slices.Contains(completed, edge.localNode)
		}
		if !done {
			return incompleteActivityDependency(edge.kind)
		}
	}
	return nil
}

func readTargetDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids []string) (map[string]targetDependencies, error) {
	rows, err := tx.QueryContext(ctx, `WITH edges AS (
		SELECT task_id AS target_id, '' AS target_node_id, project_id AS predecessor_project_id,
			predecessor_id AS predecessor_record_id, '' AS predecessor_node_id, kind, true AS task
		FROM task_dependencies WHERE (tenant_id, project_id) = ($1,$2) AND task_id=ANY($3::uuid[])
		UNION ALL
		SELECT target_record_id, target_node_id, project_id, predecessor_record_id, predecessor_node_id, kind, false
		FROM record_plan_activity_dependencies WHERE (tenant_id, project_id) = ($1,$2) AND target_record_id=ANY($3::uuid[])
		UNION ALL
		SELECT target_record_id, target_node_id, predecessor_project_id, predecessor_record_id, predecessor_node_id, kind, false
		FROM cross_project_plan_dependencies WHERE (tenant_id, target_project_id) = ($1,$2) AND target_record_id=ANY($3::uuid[])
	)
	SELECT d.target_id, d.task, d.kind, d.target_node_id,
		CASE WHEN (d.predecessor_project_id,d.predecessor_record_id)=($2,d.target_id) THEN d.predecessor_node_id ELSE '' END,
		r.id IS NOT NULL AND flow.snapshot IS NOT NULL,
		(d.predecessor_project_id=$2 OR project_scope_is_active($1,d.predecessor_project_id)) AND (`+planActivityDonePredNodeSQL+`)
	FROM edges d LEFT JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,d.predecessor_project_id,d.predecessor_record_id)
	`+planningtx.PlanActivityPredecessorFlowSQL+`
	ORDER BY d.target_id, CASE WHEN NOT d.task THEN d.kind END DESC, d.predecessor_record_id`, tenantID, projectID, ids)
	result := make(map[string]targetDependencies)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id string
		var task bool
		var edge targetDependency
		if err := row.Scan(&id, &task, &edge.kind, &edge.node, &edge.localNode, &edge.found, &edge.done); err != nil {
			return struct{}{}, err
		}
		edges := result[id]
		if task {
			edges.tasks = append(edges.tasks, edge)
		} else {
			edges.activities = append(edges.activities, edge)
			if edge.node != "" && edge.kind == taskDependencyFinishToStart {
				edges.starts = append(edges.starts, startDependency{targetNodeID: edge.node, localNodeID: edge.localNode, done: edge.done})
			}
		}
		result[id] = edges
		return struct{}{}, nil
	})
	return result, err
}

func readTargetDeliverables(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids []string, flows map[string]workitemmodel.RecordFlowSnapshot) (map[deliverableKey]deliverableStatus, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id, kind->'planDeliverables'
		FROM records r JOIN tasks t USING (tenant_id,project_id,id)
		JOIN project_config_revisions c ON (c.tenant_id,c.project_id,c.revision)=(r.tenant_id,r.project_id,r.config_revision)
		CROSS JOIN LATERAL jsonb_array_elements(c.definition->'types') kind
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND kind->>'id'=r.type_id`, tenantID, projectID, ids)
	requests, err := scanRows(rows, err, func(row scanner) (deliverableRequest, error) {
		var request deliverableRequest
		var raw []byte
		if err := row.Scan(&request.RecordID, &raw); err != nil {
			return request, err
		}
		if raw != nil {
			var plan configmodel.ProjectPlanDeliverables
			if err := json.Unmarshal(raw, &plan); err != nil {
				return request, err
			}
			request.Required = unconditionalRequiredPlanDeliverableIDs(&plan)
		}
		return request, nil
	})
	if err != nil {
		return nil, err
	}
	for id, flow := range flows {
		for _, node := range flow.NodeFlow.Nodes {
			requests = append(requests, deliverableRequest{
				deliverableKey: deliverableKey{RecordID: id, NodeID: node.ID},
				Required:       unconditionalRequiredPlanDeliverableIDs(node.PlanDeliverables),
			})
		}
	}
	if len(requests) == 0 {
		return nil, nil
	}
	return loadDeliverableStatus(ctx, tx, tenantID, projectID, requests, nil, false)
}
