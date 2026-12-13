package configmodel

import (
	"cmp"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	TaskTemplateNodeBeforeTask      = "node_before_task"
	TaskTemplateTaskBeforeNode      = "task_before_node"
	MaxTaskTemplateNodeDependencies = 250
	automaticNodeCompletionKind     = "automatic"
)

var taskTemplateConfigIdentifier = validate.ConfigIdentifierPattern

// InvalidTaskTemplateParentWorkflow returns the canonical 400 error when a task
// template references an invalid or missing parent workflow.
func InvalidTaskTemplateParentWorkflow() error {
	return errs.Invalid("invalid_task_template_parent_workflow", "任务模板须绑定父级工作项类型可用的节点流程")
}

// InvalidTaskTemplateOwnerNode returns the canonical 400 error when a template
// task targets an invalid or non-human parent workflow node.
func InvalidTaskTemplateOwnerNode() error {
	return errs.Invalid("invalid_task_template_owner_node", "模板子任务须归属父工作项所绑定流程中的人工节点")
}

// InvalidTaskTemplateInitialLinks returns the canonical 400 error for invalid initial links on item.
func InvalidTaskTemplateInitialLinks(item TaskTemplateItem, message string) error {
	return errs.Invalid("invalid_task_template_initial_links", "工序「"+item.Title+"」的创建时关联"+message)
}

// ValidTaskTemplateScheduleEndpoint reports whether endpoint names either a
// valid task item ID or a valid workflow node ID (mutually exclusive).
func ValidTaskTemplateScheduleEndpoint(endpoint TaskTemplateScheduleEndpoint) bool {
	if endpoint.TaskItemID != "" {
		return endpoint.NodeID == "" && taskTemplateConfigIdentifier.MatchString(endpoint.TaskItemID)
	}
	return taskTemplateConfigIdentifier.MatchString(endpoint.NodeID)
}

// CompareTaskTemplateScheduleRules defines canonical ordering of template schedule rules.
func CompareTaskTemplateScheduleRules(a, b TaskTemplateScheduleRule) int {
	return cmp.Or(cmp.Compare(a.Source.TaskItemID, b.Source.TaskItemID), cmp.Compare(a.Source.NodeID, b.Source.NodeID),
		cmp.Compare(a.Target.TaskItemID, b.Target.TaskItemID), cmp.Compare(a.Target.NodeID, b.Target.NodeID),
		cmp.Compare(a.SourceDate, b.SourceDate), cmp.Compare(a.TargetDate, b.TargetDate))
}

// NormalizeTaskTemplateScheduleRules validates, sorts, and normalizes template.ScheduleRules.
func NormalizeTaskTemplateScheduleRules(template *TaskTemplate) error {
	if len(template.ScheduleRules) > planningmodel.MaxRecordPlanDateRules {
		return errs.Invalid("invalid_task_template_schedule_rule", "任务模板最多配置 250 条日期规则")
	}
	rules := slices.Clone(template.ScheduleRules)
	slices.SortFunc(rules, CompareTaskTemplateScheduleRules)
	for index, rule := range rules {
		if !ValidTaskTemplateScheduleEndpoint(rule.Source) || !ValidTaskTemplateScheduleEndpoint(rule.Target) || rule.Source == rule.Target ||
			(rule.Source.TaskItemID == "" && rule.Target.TaskItemID == "") ||
			!planningmodel.ValidRecordPlanRuleDate(rule.SourceDate) || !planningmodel.ValidRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -planningmodel.MaxRecordPlanWorkdays || rule.OffsetWorkdays > planningmodel.MaxRecordPlanWorkdays ||
			(index > 0 && CompareTaskTemplateScheduleRules(rules[index-1], rule) == 0) {
			return errs.Invalid("invalid_task_template_schedule_rule", "日期规则须连接不同活动并包含子任务，指定唯一的开始或结束日期关系及 −366 至 366 个工作日偏移")
		}
		if template.ParentWorkflowID == "" && (rule.Source.NodeID != "" || rule.Target.NodeID != "") {
			return InvalidTaskTemplateParentWorkflow()
		}
	}
	template.ScheduleRules = rules
	return nil
}

// TaskTemplateScheduleRuleNodeIDs returns the sorted unique parent workflow node
// IDs referenced by rules.
func TaskTemplateScheduleRuleNodeIDs(rules []TaskTemplateScheduleRule) []string {
	var result []string
	for _, rule := range rules {
		for _, endpoint := range []TaskTemplateScheduleEndpoint{rule.Source, rule.Target} {
			if endpoint.NodeID != "" {
				result = append(result, endpoint.NodeID)
			}
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}

// ReachableNodeAncestors collects all vertices reachable by following predecessors from start.
func ReachableNodeAncestors(start string, predecessors map[string][]string) map[string]bool {
	visited := map[string]bool{start: true}
	queue := []string{start}
	for head := 0; head < len(queue); head++ {
		for _, parent := range predecessors[queue[head]] {
			if !visited[parent] {
				visited[parent] = true
				queue = append(queue, parent)
			}
		}
	}
	return visited
}

// ValidateTaskTemplateScheduleRuleGraph validates schedule rule endpoints and checks for cycles.
func ValidateTaskTemplateScheduleRuleGraph(rules []TaskTemplateScheduleRule, items map[string]TaskTemplateItem,
	nodes map[string]ProjectWorkflowNode, predecessors map[string][]string,
) (TaskTemplateItem, error) {
	validEndpoint := func(endpoint TaskTemplateScheduleEndpoint, date string) bool {
		if endpoint.TaskItemID != "" {
			return items[endpoint.TaskItemID].ID != ""
		}
		node := nodes[endpoint.NodeID]
		return node.ID != "" && (!node.Milestone || date == "finish")
	}
	for _, rule := range rules {
		item := items[rule.Target.TaskItemID]
		if item.ID == "" {
			item = items[rule.Source.TaskItemID]
		}
		if !validEndpoint(rule.Source, rule.SourceDate) || !validEndpoint(rule.Target, rule.TargetDate) {
			return item, errs.Invalid("invalid_task_template_schedule_rule", "日期规则须引用模板内的子任务或所绑定流程的节点，里程碑仅可引用截止日期")
		}
		source, target := rule.Source.GraphID(), rule.Target.GraphID()
		if ReachableNodeAncestors(source, predecessors)[target] {
			return item, errs.Invalid("task_template_schedule_rule_cycle", "模板日期规则、流程规则和排期依赖不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return TaskTemplateItem{}, nil
}

// ValidateTaskTemplateInitialLinks validates all declared initial links across template items.
func ValidateTaskTemplateInitialLinks(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) error {
	_, err := FirstInvalidTaskTemplateInitialLink(template, items, relations)
	return err
}

// FirstInvalidTaskTemplateInitialLink returns the first item with an invalid initial link declaration.
func FirstInvalidTaskTemplateInitialLink(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) (TaskTemplateItem, error) {
	type linkEdge struct{ relationID, sourceID, targetID string }
	edges := make(map[linkEdge]bool)
	for _, item := range template.Items {
		if len(item.InitialLinks) > 40 {
			return item, InvalidTaskTemplateInitialLinks(item, "最多可配置 40 条创建时关联")
		}
		for _, link := range item.InitialLinks {
			relation, exists := relations[link.RelationID]
			if !exists {
				return item, InvalidTaskTemplateInitialLinks(item, "须选择当前配置中的关联定义")
			}
			otherTypeID := template.ParentTypeID
			if link.TargetItemID != "" {
				other, exists := items[link.TargetItemID]
				if !exists || other.ID == item.ID {
					return item, InvalidTaskTemplateInitialLinks(item, "须关联父项或同一模板中的其他工序")
				}
				otherTypeID = other.TypeID
			}
			edge := linkEdge{relationID: link.RelationID, sourceID: item.ID, targetID: link.TargetItemID}
			sourceTypeID, targetTypeID := item.TypeID, otherTypeID
			switch link.Direction {
			case "forward":
			case "reverse":
				edge.sourceID, edge.targetID = edge.targetID, edge.sourceID
				sourceTypeID, targetTypeID = targetTypeID, sourceTypeID
			default:
				return item, InvalidTaskTemplateInitialLinks(item, "须指定有效的正向或反向")
			}
			if relation.SourceTypeID != sourceTypeID || relation.TargetTypeID != targetTypeID {
				return item, InvalidTaskTemplateInitialLinks(item, "所选方向的关联两端须匹配工序与被关联项的类型")
			}
			if edges[edge] {
				return item, InvalidTaskTemplateInitialLinks(item, "同一条业务关联只能声明一次")
			}
			edges[edge] = true
		}
	}
	return TaskTemplateItem{}, nil
}

// ValidateTaskTemplateNodeDependencyShape checks structural constraints of template.NodeDependencies.
func ValidateTaskTemplateNodeDependencyShape(template TaskTemplate) error {
	if (template.ParentWorkflowID == "" && len(template.NodeDependencies) != 0) ||
		(template.ParentWorkflowID != "" && !taskTemplateConfigIdentifier.MatchString(template.ParentWorkflowID)) {
		return InvalidTaskTemplateParentWorkflow()
	}
	if len(template.NodeDependencies) > MaxTaskTemplateNodeDependencies {
		return errs.Invalid("invalid_task_template_node_dependency", "每个任务模板最多可设置 250 条流程节点依赖")
	}
	for _, dependency := range template.NodeDependencies {
		if !taskTemplateConfigIdentifier.MatchString(dependency.TaskItemID) || !taskTemplateConfigIdentifier.MatchString(dependency.NodeID) ||
			(dependency.Direction != TaskTemplateNodeBeforeTask && dependency.Direction != TaskTemplateTaskBeforeNode) ||
			(dependency.Kind != planningmodel.TaskDependencyFinishToStart && dependency.Kind != planningmodel.TaskDependencyFinishToFinish) {
			return errs.Invalid("invalid_task_template_node_dependency", "流程节点依赖须指定有效子任务、节点、方向和依赖类型")
		}
	}
	return nil
}

// ValidateTaskTemplateNodeDependencies checks node dependencies and schedule rules against the parent workflow graph.
func ValidateTaskTemplateNodeDependencies(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	workflow := workflows[template.ParentWorkflowID]
	if (template.ParentWorkflowID != "" || len(template.NodeDependencies) != 0) &&
		(workflow.NodeFlow == nil || !slices.Contains(parent.WorkflowIDs, workflow.ID)) {
		return TaskTemplateItem{}, InvalidTaskTemplateParentWorkflow()
	}
	if len(template.NodeDependencies) == 0 && len(template.ScheduleRules) == 0 {
		return TaskTemplateItem{}, nil
	}
	var nodes map[string]ProjectWorkflowNode
	items := make(map[string]TaskTemplateItem, len(template.Items))
	for _, item := range template.Items {
		items[item.ID] = item
	}
	predecessors := make(map[string][]string)
	schedulePredecessors := make(map[string][]string)
	add := func(target, predecessor string, scheduleLinked bool) {
		predecessors[target] = append(predecessors[target], predecessor)
		if scheduleLinked {
			schedulePredecessors[target] = append(schedulePredecessors[target], predecessor)
		}
	}
	if flow := workflow.NodeFlow; flow != nil {
		nodes = make(map[string]ProjectWorkflowNode, len(flow.Nodes))
		for _, node := range flow.Nodes {
			nodes[node.ID] = node
		}
		for _, edge := range flow.Edges {
			add("node:"+edge.To, "node:"+edge.From, true)
		}
		for _, dependency := range flow.ActivityDependencies {
			add("node:"+dependency.TargetNodeID, "node:"+dependency.PredecessorNodeID, planningmodel.ScheduleLinkEnabled(dependency.ScheduleLinked))
		}
	}
	for _, item := range template.Items {
		target := "task:" + item.ID
		for _, predecessor := range item.DependsOn {
			add(target, "task:"+predecessor, item.ScheduleLinksPredecessor(predecessor))
		}
	}
	for _, dependency := range template.NodeDependencies {
		item, exists := items[dependency.TaskItemID]
		if !exists || nodes[dependency.NodeID].ID == "" {
			return item, errs.Invalid("invalid_task_template_node_dependency", "流程节点依赖须引用当前任务模板的子任务和所绑定流程的节点")
		}
		target, predecessor := "task:"+dependency.TaskItemID, "node:"+dependency.NodeID
		if dependency.Direction == TaskTemplateTaskBeforeNode {
			target, predecessor = predecessor, target
		}
		if slices.Contains(predecessors[target], predecessor) {
			return item, errs.Invalid("invalid_task_template_node_dependency", "同一对目标和前置活动只能配置一条流程节点依赖")
		}
		if ReachableNodeAncestors(predecessor, predecessors)[target] {
			return item, errs.Invalid("task_template_node_dependency_cycle", "流程连线和任务依赖不能形成循环")
		}
		add(target, predecessor, planningmodel.ScheduleLinkEnabled(dependency.ScheduleLinked))
	}
	if flow := workflow.NodeFlow; flow != nil {
		for _, rule := range flow.ScheduleRules {
			target, source := "node:"+rule.TargetNodeID, "node:"+rule.SourceNodeID
			if ReachableNodeAncestors(source, schedulePredecessors)[target] {
				return TaskTemplateItem{}, errs.Invalid("task_template_schedule_rule_cycle", "任务模板的依赖和父流程日期规则不能形成循环")
			}
			schedulePredecessors[target] = append(schedulePredecessors[target], source)
		}
	}
	return ValidateTaskTemplateScheduleRuleGraph(template.ScheduleRules, items, nodes, schedulePredecessors)
}

// ValidateTaskTemplateOwnerNodes verifies that every item OwnerNodeID references a human node on the bound parent workflow.
func ValidateTaskTemplateOwnerNodes(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	workflow := workflows[template.ParentWorkflowID]
	var humanNodes map[string]bool
	if workflow.NodeFlow != nil && slices.Contains(parent.WorkflowIDs, workflow.ID) {
		humanNodes = make(map[string]bool, len(workflow.NodeFlow.Nodes))
		for _, node := range workflow.NodeFlow.Nodes {
			humanNodes[node.ID] = node.Completion != automaticNodeCompletionKind
		}
	}
	for _, item := range template.Items {
		if item.OwnerNodeID != "" && !humanNodes[item.OwnerNodeID] {
			return item, InvalidTaskTemplateOwnerNode()
		}
	}
	return TaskTemplateItem{}, nil
}

// HasDisabledTaskTemplateTarget reports whether any item in template targets a disabled work-item type.
func HasDisabledTaskTemplateTarget(template TaskTemplate, disabled map[string]bool) bool {
	return slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool { return disabled[item.TypeID] })
}
