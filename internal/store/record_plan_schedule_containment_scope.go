package store

import "context"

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

func recordPlanScheduleParticipants(linked []recordPlanScheduleEdge, rules []RecordPlanDateRule) map[string]bool {
	// Routing edges can constrain dates internally without configuring a scheduling
	// relation for either endpoint. Only persisted date links and effective date
	// rules participate in node/task date containment.
	participants := make(map[string]bool)
	for _, edge := range linked {
		participants[edge.From], participants[edge.To] = true, true
	}
	for _, rule := range rules {
		participants[rule.SourceRowID], participants[rule.TargetRowID] = true, true
	}
	return participants
}

func loadRecordPlanAutoContainmentWithParticipants(ctx context.Context, access recordAccess, rootID string, flow *recordFlowSnapshot,
	rows []RecordPlanRow, participants map[string]bool) (*recordPlanAutoContainment, error) {
	if flow == nil || flow.NodeFlow == nil {
		return nil, nil
	}
	var nodeIDs, taskIDs []string
	for _, node := range flow.NodeFlow.Nodes {
		endpoint := planActivityEndpoint{recordID: rootID, nodeID: node.ID}
		if node.Completion != automaticNodeCompletion && !node.Milestone && participants[endpoint.id()] {
			nodeIDs = append(nodeIDs, node.ID)
		}
	}
	rootRowID := recordPlanRowID(rootID)
	for _, row := range rows {
		if row.Kind == "task" && row.ParentID == rootRowID && participants[row.ID] {
			taskIDs = append(taskIDs, row.RecordID)
		}
	}
	if len(nodeIDs) == 0 || len(taskIDs) == 0 {
		return nil, nil
	}
	// Load the explicit bindings for the current flow visit and active direct
	// children in the complete visible plan. A prior workflow visit's binding
	// must not apply even when the record has since returned to that workflow.
	type boundPair struct {
		pair     recordPlanAutoContainmentPair
		workflow string
		revision int64
		epoch    int64
	}
	bindings, err := queryRows(ctx, access.tx, func(row scanner) (boundPair, error) {
		var binding boundPair
		var nodeID, taskID string
		err := row.Scan(&nodeID, &taskID, &binding.workflow, &binding.revision, &binding.epoch)
		binding.pair.NodeRowID = (planActivityEndpoint{recordID: rootID, nodeID: nodeID}).id()
		binding.pair.TaskRowID = recordPlanRowID(taskID)
		return binding, err
	}, `SELECT binding.owner_node_id,binding.task_id,
		binding.owner_flow_key,binding.owner_flow_revision,binding.owner_workflow_epoch
		FROM records r JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=
			(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND task.archived_at IS NULL
			AND binding.owner_node_id=ANY($4::text[]) AND binding.task_id=ANY($5::uuid[])
		ORDER BY binding.owner_node_id COLLATE "C",binding.task_id`,
		access.actor.TenantID, access.projectID, rootID, nodeIDs, taskIDs)
	if err != nil || len(bindings) == 0 {
		return nil, err
	}
	active := bindings[0]
	result := recordPlanAutoContainment{WorkflowID: active.workflow, WorkflowRevision: active.revision, WorkflowEpoch: active.epoch,
		Pairs: make([]recordPlanAutoContainmentPair, 0, len(bindings))}
	for _, binding := range bindings {
		result.Pairs = append(result.Pairs, binding.pair)
	}
	return &result, nil
}
