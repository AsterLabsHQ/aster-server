package store

import "slices"

const maxTaskTemplateNodeDependencies = 250

func invalidTaskTemplateParentWorkflow() error {
	return invalid("invalid_task_template_parent_workflow", "任务模板须绑定父级工作项类型可用的节点流程")
}

func validateTaskTemplateNodeDependencyShape(template TaskTemplate) error {
	if (template.ParentWorkflowID == "" && len(template.NodeDependencies) != 0) ||
		(template.ParentWorkflowID != "" && !configIdentifier.MatchString(template.ParentWorkflowID)) {
		return invalidTaskTemplateParentWorkflow()
	}
	if len(template.NodeDependencies) > maxTaskTemplateNodeDependencies {
		return invalid("invalid_task_template_node_dependency", "每个任务模板最多可设置 250 条流程节点依赖")
	}
	for _, dependency := range template.NodeDependencies {
		if !configIdentifier.MatchString(dependency.TaskItemID) || !configIdentifier.MatchString(dependency.NodeID) ||
			(dependency.Direction != taskTemplateNodeBeforeTask && dependency.Direction != taskTemplateTaskBeforeNode) ||
			(dependency.Kind != taskDependencyFinishToStart && dependency.Kind != taskDependencyFinishToFinish) {
			return invalid("invalid_task_template_node_dependency", "流程节点依赖须指定有效子任务、节点、方向和依赖类型")
		}
	}
	return nil
}

// Task and node IDs are local to their respective definitions. Keep their
// namespaces separate when joining authored dependency graphs.
func validateTaskTemplateNodeDependencies(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	workflow := workflows[template.ParentWorkflowID]
	if (template.ParentWorkflowID != "" || len(template.NodeDependencies) != 0) &&
		(workflow.NodeFlow == nil || !slices.Contains(parent.WorkflowIDs, workflow.ID)) {
		return TaskTemplateItem{}, invalidTaskTemplateParentWorkflow()
	}
	if len(template.NodeDependencies) == 0 && len(template.ScheduleRules) == 0 {
		return TaskTemplateItem{}, nil
	}
	var nodes map[string]ProjectWorkflowNode
	items := indexBy(template.Items, func(item TaskTemplateItem) string { return item.ID })
	predecessors := make(map[string][]string)
	schedulePredecessors := make(map[string][]string)
	add := func(target, predecessor string, scheduleLinked bool) {
		predecessors[target] = append(predecessors[target], predecessor)
		if scheduleLinked {
			schedulePredecessors[target] = append(schedulePredecessors[target], predecessor)
		}
	}
	if flow := workflow.NodeFlow; flow != nil {
		nodes = indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
		for _, edge := range flow.Edges {
			add("node:"+edge.To, "node:"+edge.From, true)
		}
		for _, dependency := range flow.ActivityDependencies {
			add("node:"+dependency.TargetNodeID, "node:"+dependency.PredecessorNodeID, scheduleLinkEnabled(dependency.ScheduleLinked))
		}
	}
	for _, item := range template.Items {
		target := "task:" + item.ID
		for _, predecessor := range item.DependsOn {
			add(target, "task:"+predecessor, item.scheduleLinksPredecessor(predecessor))
		}
	}
	for _, dependency := range template.NodeDependencies {
		item, exists := items[dependency.TaskItemID]
		if !exists || nodes[dependency.NodeID].ID == "" {
			return item, invalid("invalid_task_template_node_dependency", "流程节点依赖须引用当前任务模板的子任务和所绑定流程的节点")
		}
		target, predecessor := "task:"+dependency.TaskItemID, "node:"+dependency.NodeID
		if dependency.Direction == taskTemplateTaskBeforeNode {
			target, predecessor = predecessor, target
		}
		if slices.Contains(predecessors[target], predecessor) {
			return item, invalid("invalid_task_template_node_dependency", "同一对目标和前置活动只能配置一条流程节点依赖")
		}
		if reachableNodeAncestors(predecessor, predecessors)[target] {
			return item, invalid("task_template_node_dependency_cycle", "流程连线和任务依赖不能形成循环")
		}
		add(target, predecessor, scheduleLinkEnabled(dependency.ScheduleLinked))
	}
	// Date rules constrain planning separately from the workflow's execution order.
	if flow := workflow.NodeFlow; flow != nil {
		for _, rule := range flow.ScheduleRules {
			target, source := "node:"+rule.TargetNodeID, "node:"+rule.SourceNodeID
			if reachableNodeAncestors(source, schedulePredecessors)[target] {
				return TaskTemplateItem{}, invalid("task_template_schedule_rule_cycle", "任务模板的依赖和父流程日期规则不能形成循环")
			}
			schedulePredecessors[target] = append(schedulePredecessors[target], source)
		}
	}
	return validateTaskTemplateScheduleRuleGraph(template.ScheduleRules, items, nodes, schedulePredecessors)
}
