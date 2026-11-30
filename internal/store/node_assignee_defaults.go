package store

import "slices"

const (
	NodeAssigneeDefaultsFirstMatch = "first_match"
	NodeAssigneeDefaultsUnion      = "union"
)

type NodeAssigneeDefaults struct {
	Mode     string                     `json:"mode"`
	Rules    []NodeAssigneeDefaultRule  `json:"rules"`
	Fallback *NodeAssigneeDefaultSource `json:"fallback,omitempty"`
}

type NodeAssigneeDefaultRule struct {
	ID              string                 `json:"id"`
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions,omitempty"`
	BindingKey      string                 `json:"bindingKey,omitempty"`
	RoleIDs         []string               `json:"roleIds,omitempty"`
}

type NodeAssigneeDefaultSource struct {
	BindingKey string   `json:"bindingKey,omitempty"`
	RoleIDs    []string `json:"roleIds,omitempty"`
}

func normalizeNodeAssigneeDefaults(node *ProjectWorkflowNode) error {
	defaults := node.AssigneeDefaults
	if defaults == nil {
		return nil
	}
	if node.Completion == automaticNodeCompletion || node.ResourceID != "" ||
		effectiveNodeAssigneeMode(*node) == NodeAssigneeModeRoleLinked {
		return invalid("invalid_node_assignee_defaults", "只有独立分配负责人的节点可以配置默认人员")
	}
	if (defaults.Mode != NodeAssigneeDefaultsFirstMatch && defaults.Mode != NodeAssigneeDefaultsUnion) ||
		len(defaults.Rules) > 40 || (len(defaults.Rules) == 0 && defaults.Fallback == nil) {
		return invalid("invalid_node_assignee_defaults", "请选择默认人员匹配方式，并配置统一默认来源或最多 40 条条件规则")
	}
	defaults.Rules = sliceOrEmpty(defaults.Rules)
	seen := make(map[string]bool, len(defaults.Rules))
	for i := range defaults.Rules {
		rule := &defaults.Rules[i]
		if !configIdentifier.MatchString(rule.ID) || seen[rule.ID] ||
			(rule.BusinessLineKey != "" && !configIdentifier.MatchString(rule.BusinessLineKey)) ||
			(rule.BusinessLineKey == "" && len(rule.Conditions) == 0) || len(rule.Conditions) > 8 {
			return invalid("invalid_node_assignee_default_rule", "默认人员规则须具有唯一标识，并配置业务线匹配键或 1 到 8 个字段条件")
		}
		seen[rule.ID] = true
		if err := normalizeRuleFieldConditions(rule.Conditions, "invalid_node_assignee_default_condition", "默认人员条件须使用有效的单选选项标识"); err != nil {
			return err
		}
		if err := validateNodeAssigneeDefaultSource(*node, rule.BindingKey, rule.RoleIDs); err != nil {
			return err
		}
	}
	if source := defaults.Fallback; source != nil {
		return validateNodeAssigneeDefaultSource(*node, source.BindingKey, source.RoleIDs)
	}
	return nil
}

func validateNodeAssigneeDefaultSource(node ProjectWorkflowNode, bindingKey string, roleIDs []string) error {
	if effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect {
		if configIdentifier.MatchString(bindingKey) && len(roleIDs) == 0 {
			return nil
		}
		return invalid("invalid_node_assignee_default_source", "直接分配节点须填写项目默认人员映射键")
	}
	if bindingKey == "" && len(roleIDs) > 0 && validDefinitionIDs(roleIDs, 80) &&
		!slices.ContainsFunc(roleIDs, func(id string) bool { return !slices.Contains(node.RoleIDs, id) }) {
		return nil
	}
	return invalid("invalid_node_assignee_default_source", "角色范围节点须从节点候选角色中选择默认人员来源")
}

func validateNodeAssigneeDefaultConditions(node ProjectWorkflowNode, fields map[string]ProjectField, bound, restricted map[string]bool) error {
	if node.AssigneeDefaults == nil {
		return nil
	}
	for _, rule := range node.AssigneeDefaults.Rules {
		for _, condition := range rule.Conditions {
			if bound == nil {
				edgeCondition := ProjectNodeCondition(condition)
				if err := validateProjectNodeConditionReference(&edgeCondition, fields); err != nil {
					return invalid("invalid_node_assignee_default_condition", "默认人员条件须引用已定义的布尔或单选字段及有效值")
				}
			} else if err := validateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
				return invalid("invalid_node_assignee_default_condition", "默认人员条件须使用工作项类型公开可读的布尔或单选字段及有效值")
			}
		}
	}
	return nil
}

func rewriteNodeAssigneeDefaults(defaults *NodeAssigneeDefaults, rewrite func(kind, id string) string, roles func([]string) []string) *NodeAssigneeDefaults {
	if defaults == nil {
		return nil
	}
	result := *defaults
	result.Rules = slices.Clone(defaults.Rules)
	for i := range result.Rules {
		rule := &result.Rules[i]
		rule.Conditions = rewriteRuleFieldConditions(rule.Conditions, rewrite)
		rule.RoleIDs = roles(rule.RoleIDs)
	}
	if defaults.Fallback != nil {
		fallback := *defaults.Fallback
		fallback.RoleIDs = roles(fallback.RoleIDs)
		result.Fallback = &fallback
	}
	return &result
}
