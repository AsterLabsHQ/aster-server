package planning

import (
	"context"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

type recordPlanAutoContainment struct {
	WorkflowID       string                          `json:"workflowId"`
	WorkflowRevision int64                           `json:"workflowRevision"`
	WorkflowEpoch    int64                           `json:"workflowEpoch"`
	Pairs            []recordPlanAutoContainmentPair `json:"pairs"`
}

type recordPlanAutoContainmentPair struct {
	NodeRowID string `json:"nodeRowId"`
	TaskRowID string `json:"taskRowId"`
}

type recordPlanNodeContainment struct {
	NodeID           string                          `json:"nodeId"`
	WorkflowID       string                          `json:"workflowId"`
	WorkflowRevision int64                           `json:"workflowRevision"`
	WorkflowEpoch    int64                           `json:"workflowEpoch"`
	Tasks            []recordPlanNodeContainmentTask `json:"tasks"`
}

type recordPlanNodeContainmentTask struct {
	ID        string `json:"id"`
	Revision  int64  `json:"revision"`
	StartDate string `json:"startDate,omitempty"`
	DueDate   string `json:"dueDate,omitempty"`
}

type recordPlanScheduleChangeContainment struct {
	RowID            string   `json:"rowId"`
	Direction        string   `json:"direction"`
	AuthorityNodeIDs []string `json:"authorityNodeIds,omitempty"`
}

func recordPlanScheduleParticipants(linked []recordPlanScheduleEdge, rules []planningbiz.RecordPlanDateRule) map[string]bool {
	participants := make(map[string]bool)
	for _, edge := range linked {
		participants[edge.From], participants[edge.To] = true, true
	}
	for _, rule := range rules {
		participants[rule.SourceRowID], participants[rule.TargetRowID] = true, true
	}
	return participants
}

func loadRecordPlanAutoContainmentWithParticipants(ctx context.Context, access planAccess, rootID string, flow *workitemmodel.RecordFlowSnapshot,
	rows []planningbiz.RecordPlanRow, participants map[string]bool) (*recordPlanAutoContainment, error) {
	if flow == nil || flow.NodeFlow == nil {
		return nil, nil
	}
	var nodeIDs, taskIDs []string
	for _, node := range flow.NodeFlow.Nodes {
		endpoint := planningmodel.PlanActivityEndpoint{RecordID: rootID, NodeID: node.ID}
		if node.Completion != workitemmodel.AutomaticNodeCompletion && !node.Milestone && participants[endpoint.ID()] {
			nodeIDs = append(nodeIDs, node.ID)
		}
	}
	rootRowID := planningmodel.RecordPlanRowID(rootID)
	for _, row := range rows {
		if row.Kind == "task" && row.ParentID == rootRowID && participants[row.ID] {
			taskIDs = append(taskIDs, row.RecordID)
		}
	}
	return loadRecordPlanNodeBindings(ctx, access, rootID, nodeIDs, taskIDs)
}

func loadRecordPlanNodeBindings(ctx context.Context, access planAccess, rootID string, nodeIDs, taskIDs []string) (*recordPlanAutoContainment, error) {
	if len(nodeIDs) == 0 || len(taskIDs) == 0 {
		return nil, nil
	}
	type boundPair struct {
		pair     recordPlanAutoContainmentPair
		workflow string
		revision int64
		epoch    int64
	}
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT binding.owner_node_id,binding.task_id,
		binding.owner_flow_key,binding.owner_flow_revision,binding.owner_workflow_epoch
		FROM records r JOIN record_node_task_bindings binding ON `+planningtx.CurrentRecordTaskNodeScopeSQL+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=
			(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND task.archived_at IS NULL
			AND binding.owner_node_id=ANY($4::text[]) AND binding.task_id=ANY($5::uuid[])
		ORDER BY binding.owner_node_id COLLATE "C",binding.task_id`,
		access.tenantID(), access.projectID, rootID, nodeIDs, taskIDs)
	bindings, err := scanRows(qRows, qErr, func(row scanner) (boundPair, error) {
		var binding boundPair
		var nodeID, taskID string
		err := row.Scan(&nodeID, &taskID, &binding.workflow, &binding.revision, &binding.epoch)
		binding.pair.NodeRowID = (planningmodel.PlanActivityEndpoint{RecordID: rootID, NodeID: nodeID}).ID()
		binding.pair.TaskRowID = planningmodel.RecordPlanRowID(taskID)
		return binding, err
	})
	if err != nil || len(bindings) == 0 {
		return nil, err
	}
	active := bindings[0]
	result := recordPlanAutoContainment{
		WorkflowID:       active.workflow,
		WorkflowRevision: active.revision,
		WorkflowEpoch:    active.epoch,
		Pairs:            make([]recordPlanAutoContainmentPair, 0, len(bindings)),
	}
	for _, binding := range bindings {
		result.Pairs = append(result.Pairs, binding.pair)
	}
	return &result, nil
}
