package store

import (
	"maps"
	"slices"
)

const (
	roleDefaultBusinessLineNearest = "nearest"
	roleDefaultBusinessLineUnion   = "union"
)

type RoleDefaultRule struct {
	ID              string                 `json:"id"`
	RoleID          string                 `json:"roleId"`
	BindingKey      string                 `json:"bindingKey"`
	WorkflowID      string                 `json:"workflowId,omitempty"`
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions,omitempty"`
}

func normalizeRoleDefaultRules(rules []RoleDefaultRule) error {
	if len(rules) > 40 {
		return invalid("invalid_role_default_rule", "每种工作项类型最多配置 40 条角色默认人员规则")
	}
	ids := make(map[string]bool, len(rules))
	for i := range rules {
		rule := &rules[i]
		if !configIdentifier.MatchString(rule.ID) || ids[rule.ID] || !configIdentifier.MatchString(rule.RoleID) ||
			!configIdentifier.MatchString(rule.BindingKey) ||
			(rule.BusinessLineKey != "" && !configIdentifier.MatchString(rule.BusinessLineKey)) ||
			(rule.WorkflowID != "" && !configIdentifier.MatchString(rule.WorkflowID)) || len(rule.Conditions) > 8 {
			return invalid("invalid_role_default_rule", "角色默认人员规则须具有唯一标识、有效角色及人员映射键，可配置一个业务线匹配键和最多 8 个字段条件")
		}
		ids[rule.ID] = true
		if err := normalizeRuleFieldConditions(rule.Conditions, "invalid_role_default_condition", "角色默认人员规则须使用有效的单选选项标识"); err != nil {
			return err
		}
	}
	return nil
}

func validateRoleDefaultBusinessLineModes(modes map[string]string) error {
	if len(modes) > 80 {
		return invalidRoleDefaultBusinessLineMode()
	}
	for roleID, mode := range modes {
		if !configIdentifier.MatchString(roleID) || !validRoleDefaultBusinessLineMode(mode) {
			return invalidRoleDefaultBusinessLineMode()
		}
	}
	return nil
}

func validRoleDefaultBusinessLineMode(mode string) bool {
	return mode == roleDefaultBusinessLineNearest || mode == roleDefaultBusinessLineUnion
}

func invalidRoleDefaultBusinessLineMode() error {
	return invalid("invalid_role_default_business_line_mode", "默认人员的业务线规则须使用已绑定角色。只有多人角色可选择合并人员")
}

func validateRoleDefaultRule(rule RoleDefaultRule, kind ProjectWorkItemType, fields map[string]ProjectField, workflows map[string]ProjectWorkflow, bound, restricted, roles map[string]bool) error {
	if !roles[rule.RoleID] {
		return invalid("invalid_role_default_rule", "角色默认人员规则须使用此工作项类型已绑定的角色")
	}
	if rule.WorkflowID != "" && (workflows[rule.WorkflowID].ID == "" || !slices.Contains(kind.WorkflowIDs, rule.WorkflowID)) {
		return invalid("invalid_role_default_rule", "角色默认人员规则须使用此工作项类型已绑定的流程")
	}
	for _, condition := range rule.Conditions {
		if err := validateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
			return invalid("invalid_role_default_condition", "角色默认人员规则须使用此工作项类型公开可读的布尔或单选字段及有效选项")
		}
	}
	return nil
}

func rewriteRoleDefaultRules(rules []RoleDefaultRule, rewrite func(kind, id string) string) []RoleDefaultRule {
	result := slices.Clone(rules)
	for i := range result {
		rule := &result[i]
		rule.RoleID = rewrite(projectDefinitionRole, rule.RoleID)
		rule.WorkflowID = rewrite(projectDefinitionWorkflow, rule.WorkflowID)
		rule.Conditions = rewriteRuleFieldConditions(rule.Conditions, rewrite)
	}
	return result
}

func rewriteRoleDefaultBusinessLineModes(modes map[string]string, rewrite func(kind, id string) string) map[string]string {
	if len(modes) == 0 {
		return nil
	}
	result := make(map[string]string, len(modes))
	for _, roleID := range slices.Sorted(maps.Keys(modes)) {
		result[rewrite(projectDefinitionRole, roleID)] = modes[roleID]
	}
	return result
}
