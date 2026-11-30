package store

import (
	"cmp"
	"slices"
)

type TaskTemplateScheduleEndpoint struct {
	TaskItemID string `json:"taskItemId,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
}

type TaskTemplateScheduleRule struct {
	Source         TaskTemplateScheduleEndpoint `json:"source"`
	Target         TaskTemplateScheduleEndpoint `json:"target"`
	SourceDate     string                       `json:"sourceDate"`
	TargetDate     string                       `json:"targetDate"`
	OffsetWorkdays int                          `json:"offsetWorkdays"`
}

func (endpoint TaskTemplateScheduleEndpoint) valid() bool {
	if endpoint.TaskItemID != "" {
		return endpoint.NodeID == "" && configIdentifier.MatchString(endpoint.TaskItemID)
	}
	return configIdentifier.MatchString(endpoint.NodeID)
}

func (endpoint TaskTemplateScheduleEndpoint) graphID() string {
	if endpoint.TaskItemID != "" {
		return "task:" + endpoint.TaskItemID
	}
	return "node:" + endpoint.NodeID
}

func normalizeTaskTemplateScheduleRules(template *TaskTemplate) error {
	if len(template.ScheduleRules) > maxRecordPlanDateRules {
		return invalid("invalid_task_template_schedule_rule", "任务模板最多配置 250 条日期规则")
	}
	rules := slices.Clone(template.ScheduleRules)
	slices.SortFunc(rules, compareTaskTemplateScheduleRules)
	for index, rule := range rules {
		if !rule.Source.valid() || !rule.Target.valid() || rule.Source == rule.Target ||
			(rule.Source.TaskItemID == "" && rule.Target.TaskItemID == "") ||
			!validRecordPlanRuleDate(rule.SourceDate) || !validRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -maxRecordPlanWorkdays || rule.OffsetWorkdays > maxRecordPlanWorkdays ||
			(index > 0 && compareTaskTemplateScheduleRules(rules[index-1], rule) == 0) {
			return invalid("invalid_task_template_schedule_rule", "日期规则须连接不同活动并包含子任务，指定唯一的开始或结束日期关系及 −366 至 366 个工作日偏移")
		}
		if template.ParentWorkflowID == "" && (rule.Source.NodeID != "" || rule.Target.NodeID != "") {
			return invalidTaskTemplateParentWorkflow()
		}
	}
	template.ScheduleRules = rules
	return nil
}

func compareTaskTemplateScheduleRules(a, b TaskTemplateScheduleRule) int {
	return cmp.Or(cmp.Compare(a.Source.TaskItemID, b.Source.TaskItemID), cmp.Compare(a.Source.NodeID, b.Source.NodeID),
		cmp.Compare(a.Target.TaskItemID, b.Target.TaskItemID), cmp.Compare(a.Target.NodeID, b.Target.NodeID),
		cmp.Compare(a.SourceDate, b.SourceDate), cmp.Compare(a.TargetDate, b.TargetDate))
}

func validateTaskTemplateScheduleRuleGraph(rules []TaskTemplateScheduleRule, items map[string]TaskTemplateItem,
	nodes map[string]ProjectWorkflowNode, predecessors map[string][]string) (TaskTemplateItem, error) {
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
			return item, invalid("invalid_task_template_schedule_rule", "日期规则须引用模板内的子任务或所绑定流程的节点，里程碑仅可引用截止日期")
		}
		source, target := rule.Source.graphID(), rule.Target.graphID()
		if reachableNodeAncestors(source, predecessors)[target] {
			return item, invalid("task_template_schedule_rule_cycle", "模板日期规则、流程规则和排期依赖不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return TaskTemplateItem{}, nil
}
