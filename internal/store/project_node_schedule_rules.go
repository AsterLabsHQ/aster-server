package store

import (
	"cmp"
	"slices"
)

const maxProjectNodeScheduleRules = 250

type ProjectNodeScheduleRule struct {
	SourceNodeID   string `json:"sourceNodeId"`
	TargetNodeID   string `json:"targetNodeId"`
	SourceDate     string `json:"sourceDate"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

func normalizeProjectNodeScheduleRules(flow *ProjectNodeFlow) error {
	if len(flow.ScheduleRules) > maxProjectNodeScheduleRules {
		return invalid("invalid_project_node_schedule_rule", "每条节点流最多配置 250 条日期规则")
	}
	rules := slices.Clone(flow.ScheduleRules)
	slices.SortFunc(rules, compareProjectNodeScheduleRules)
	for i, rule := range rules {
		if !configIdentifier.MatchString(rule.SourceNodeID) || !configIdentifier.MatchString(rule.TargetNodeID) ||
			rule.SourceNodeID == rule.TargetNodeID || !validRecordPlanRuleDate(rule.SourceDate) || !validRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -maxRecordPlanWorkdays || rule.OffsetWorkdays > maxRecordPlanWorkdays {
			return invalid("invalid_project_node_schedule_rule", "日期规则须指定不同节点、开始或结束日期及 -366 至 366 的工作日偏移")
		}
		if i > 0 && compareProjectNodeScheduleRules(rules[i-1], rule) == 0 {
			return invalid("invalid_project_node_schedule_rule", "相同的节点及日期引用只能配置一条日期规则")
		}
	}
	flow.ScheduleRules = rules
	return nil
}

func compareProjectNodeScheduleRules(a, b ProjectNodeScheduleRule) int {
	return cmp.Or(cmp.Compare(a.TargetNodeID, b.TargetNodeID), cmp.Compare(a.SourceNodeID, b.SourceNodeID),
		cmp.Compare(a.TargetDate, b.TargetDate), cmp.Compare(a.SourceDate, b.SourceDate))
}

func validateProjectNodeScheduleRuleGraph(rules []ProjectNodeScheduleRule, nodes map[string]ProjectWorkflowNode,
	predecessors map[string][]string, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	for _, rule := range rules {
		target, source := rule.TargetNodeID, rule.SourceNodeID
		at := projectPublicationItem(location, target, nodes[target].Name)
		if nodes[target].ID == "" || nodes[source].ID == "" || target == source {
			return at, invalid("invalid_project_node_schedule_rule", "日期规则须连接当前流程内的不同节点")
		}
		if (nodes[source].Milestone && rule.SourceDate == "start") || (nodes[target].Milestone && rule.TargetDate == "start") {
			return at, invalid("invalid_project_node_schedule_rule", "里程碑的日期规则只可引用截止日期")
		}
		if reachableNodeAncestors(source, predecessors)[target] {
			return at, invalid("project_node_schedule_rule_cycle", "日期规则、节点活动依赖和流程前进连线不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return location, nil
}
