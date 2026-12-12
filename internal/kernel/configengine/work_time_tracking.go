package configengine

const (
	WorkTimeTrackingDisabled = "disabled"
	WorkTimeTrackingWorkItem = "work_item"
	WorkTimeTrackingNode     = "node"
	WorkTimeTrackingAll      = "all"
)

func EffectiveWorkTimeTracking(mode string) string {
	if mode == "" {
		return WorkTimeTrackingAll
	}
	return mode
}

func ValidateWorkTimeTracking(mode string) error {
	switch EffectiveWorkTimeTracking(mode) {
	case WorkTimeTrackingDisabled, WorkTimeTrackingWorkItem, WorkTimeTrackingNode, WorkTimeTrackingAll:
		return nil
	default:
		return invalid("invalid_work_time_tracking", "请选择关闭、工作项、节点或全部工时登记范围")
	}
}

func WorkTimeTrackingAllowsNode(mode string) bool {
	mode = EffectiveWorkTimeTracking(mode)
	return mode == WorkTimeTrackingNode || mode == WorkTimeTrackingAll
}

func ValidateProjectNodeWorkTime(node ProjectWorkflowNode) error {
	if node.RequireActualWorkTime && (node.Completion == AutomaticNodeCompletion || node.Milestone || node.TimeTrackingDisabled) {
		return invalid("invalid_project_node_work_time", "仅允许登记工时的手动非里程碑节点可要求填写实际工时")
	}
	return nil
}
