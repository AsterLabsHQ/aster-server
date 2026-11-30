package store

import (
	"encoding/json"
	"slices"
)

type WorkflowSelectionRule struct {
	ID              string                 `json:"id"`
	WorkflowID      string                 `json:"workflowId"`
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions"`
}

func normalizeWorkflowSelectionRules(rules []WorkflowSelectionRule) error {
	if len(rules) > 40 {
		return invalid("invalid_workflow_selection_rule", "每种工作项类型最多配置 40 条流程选择规则")
	}
	ids := make(map[string]bool, len(rules))
	for i := range rules {
		rule := &rules[i]
		if !configIdentifier.MatchString(rule.ID) || ids[rule.ID] || !configIdentifier.MatchString(rule.WorkflowID) ||
			(rule.BusinessLineKey != "" && !configIdentifier.MatchString(rule.BusinessLineKey)) ||
			(rule.BusinessLineKey == "" && len(rule.Conditions) == 0) || len(rule.Conditions) > 8 {
			return invalid("invalid_workflow_selection_rule", "流程选择规则须具有唯一标识和有效流程标识，并配置业务线匹配键或 1 到 8 个字段条件")
		}
		ids[rule.ID] = true
		rule.Conditions = sliceOrEmpty(rule.Conditions)
		if err := normalizeRuleFieldConditions(rule.Conditions, "invalid_workflow_selection_condition", "流程选择规则须使用有效的单选选项标识"); err != nil {
			return err
		}
	}
	return nil
}

func normalizeRuleFieldConditions(conditions []ProjectFormCondition, code, invalidOptionMessage string) error {
	fields := make(map[string]bool, len(conditions))
	for i := range conditions {
		condition := &conditions[i]
		value, valid := normalizeProjectConditionValue(condition.Equals)
		if !valid || !configIdentifier.MatchString(condition.FieldID) || fields[condition.FieldID] {
			return invalid(code, "每条规则的条件须使用不重复的字段及布尔值或单选选项")
		}
		if value[0] == '"' {
			var optionID string
			if json.Unmarshal(value, &optionID) != nil || !configIdentifier.MatchString(optionID) {
				return invalid(code, invalidOptionMessage)
			}
		}
		condition.Equals = value
		fields[condition.FieldID] = true
	}
	return nil
}

func validateWorkflowSelectionRule(rule WorkflowSelectionRule, kind ProjectWorkItemType, fields map[string]ProjectField, workflows map[string]ProjectWorkflow, bound, restricted map[string]bool) error {
	if workflows[rule.WorkflowID].ID == "" || !slices.Contains(kind.WorkflowIDs, rule.WorkflowID) {
		return invalid("invalid_workflow_selection_rule", "流程选择规则须指向此工作项类型已绑定的流程")
	}
	for _, condition := range rule.Conditions {
		if err := validateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
			return invalid("invalid_workflow_selection_condition", "流程选择规则须使用此工作项类型公开可读的布尔或单选字段及有效选项")
		}
	}
	return nil
}

func selectRecordCreationWorkflowForBusinessLine(kind ProjectWorkItemType, explicit string, values map[string]json.RawMessage, businessLineKey string) string {
	if explicit != "" {
		return explicit
	}
	for _, rule := range kind.WorkflowSelectionRules {
		if (rule.BusinessLineKey != "" || len(rule.Conditions) != 0) &&
			recordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, values) {
			return rule.WorkflowID
		}
	}
	return kind.DefaultWorkflowID
}

func recordCreationRuleMatches(conditions []ProjectFormCondition, requiredBusinessLineKey, selectedBusinessLineKey string, values map[string]json.RawMessage) bool {
	return (requiredBusinessLineKey == "" || requiredBusinessLineKey == selectedBusinessLineKey) &&
		!slices.ContainsFunc(conditions, func(condition ProjectFormCondition) bool {
			return !projectFormConditionMatches(&condition, values)
		})
}

func rewriteWorkflowSelectionRules(rules []WorkflowSelectionRule, rewrite func(kind, id string) string) []WorkflowSelectionRule {
	result := slices.Clone(rules)
	for i := range result {
		rule := &result[i]
		rule.WorkflowID = rewrite(projectDefinitionWorkflow, rule.WorkflowID)
		rule.Conditions = sliceOrEmpty(rewriteRuleFieldConditions(rule.Conditions, rewrite))
	}
	return result
}

func rewriteRuleFieldConditions(conditions []ProjectFormCondition, rewrite func(kind, id string) string) []ProjectFormCondition {
	result := slices.Clone(conditions)
	for i := range result {
		condition := &result[i]
		condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
		condition.Equals = slices.Clone(condition.Equals)
	}
	return result
}
