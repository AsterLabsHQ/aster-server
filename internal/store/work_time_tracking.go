package store

import "context"

const (
	WorkTimeTrackingDisabled = "disabled"
	WorkTimeTrackingWorkItem = "work_item"
	WorkTimeTrackingNode     = "node"
	WorkTimeTrackingAll      = "all"
)

func effectiveWorkTimeTracking(mode string) string {
	if mode == "" {
		return WorkTimeTrackingAll
	}
	return mode
}

func validateWorkTimeTracking(mode string) error {
	switch effectiveWorkTimeTracking(mode) {
	case WorkTimeTrackingDisabled, WorkTimeTrackingWorkItem, WorkTimeTrackingNode, WorkTimeTrackingAll:
		return nil
	default:
		return invalid("invalid_work_time_tracking", "请选择关闭、工作项、节点或全部工时登记范围")
	}
}

func workTimeTrackingAllowsNode(mode string) bool {
	mode = effectiveWorkTimeTracking(mode)
	return mode == WorkTimeTrackingNode || mode == WorkTimeTrackingAll
}

func validateProjectNodeWorkTime(node ProjectWorkflowNode) error {
	if node.RequireActualWorkTime && (node.Completion == automaticNodeCompletion || node.Milestone || node.TimeTrackingDisabled) {
		return invalid("invalid_project_node_work_time", "仅允许登记工时的手动非里程碑节点可要求填写实际工时")
	}
	return nil
}

func (scope configScope) checkPinnedNodeWorkTimeTracking(ctx context.Context, typeIDs []string) error {
	if len(typeIDs) == 0 {
		return nil
	}
	// Archived items can be restored, so their active workflow pin still counts.
	return scope.requireNoMatch(ctx, "work_time_tracking_required_by_pinned_flow", "已有工作项的固定节点流程要求登记实际工时，不能关闭节点工时登记",
		`SELECT EXISTS (SELECT 1 FROM project_record_flows flow
			WHERE (flow.tenant_id,flow.project_id)=($1,$2) AND flow.type_id=ANY($3::text[])
			AND (flow.snapshot #> '{nodeFlow,nodes}') @> '[{"requireActualWorkTime":true}]'::jsonb
			AND EXISTS (SELECT 1 FROM records r WHERE (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
				= (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)))`, typeIDs)
}
