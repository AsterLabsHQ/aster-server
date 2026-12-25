package configengine

import (
	"encoding/json"
	"maps"
	"slices"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	RoleAppearanceAlways      = "always"
	RoleAppearanceManual      = "manual"
	RoleAppearanceConditional = "conditional"

	RoleDefaultBusinessLineNearest = "nearest"
	RoleDefaultBusinessLineUnion   = "union"

	NodeAssigneeDefaultsFirstMatch = "first_match"
	NodeAssigneeDefaultsUnion      = "union"
)

func NormalizeRoleAppearancePolicies(policies map[string]RoleAppearancePolicy) error {
	if len(policies) > 80 {
		return invalid("invalid_role_appearance_policy", "每种工作项类型最多配置 80 个角色出现策略")
	}
	for _, roleID := range slices.Sorted(maps.Keys(policies)) {
		policy := policies[roleID]
		if !configIdentifier.MatchString(roleID) || !validRoleAppearanceMode(policy.Mode) {
			return invalid("invalid_role_appearance_policy", "角色出现策略须使用有效角色和出现方式")
		}
		if policy.Mode == RoleAppearanceConditional {
			if len(policy.Groups) == 0 || len(policy.Groups) > 40 {
				return invalid("invalid_role_appearance_policy", "条件出现策略须配置 1 到 40 组条件")
			}
		} else if len(policy.Groups) != 0 {
			return invalid("invalid_role_appearance_policy", "仅条件出现策略可配置条件组")
		}
		for _, group := range policy.Groups {
			if (group.BusinessLineKey != "" && !configIdentifier.MatchString(group.BusinessLineKey)) ||
				(group.BusinessLineKey == "" && len(group.Conditions) == 0) || len(group.Conditions) > 8 {
				return invalid("invalid_role_appearance_condition", "角色出现条件组须配置有效的业务线匹配键或 1 到 8 个字段条件")
			}
			if err := NormalizeRuleFieldConditions(group.Conditions, "invalid_role_appearance_condition", "角色出现条件须使用有效的单选选项标识"); err != nil {
				return err
			}
		}
	}
	return nil
}

func validRoleAppearanceMode(mode string) bool {
	return mode == RoleAppearanceAlways || mode == RoleAppearanceManual || mode == RoleAppearanceConditional
}

func ValidateRoleAppearancePolicy(roleID string, policy RoleAppearancePolicy, fields map[string]ProjectField, bound, restricted, roles map[string]bool) error {
	if !roles[roleID] {
		return invalid("invalid_role_appearance_policy", "角色出现策略须使用此工作项类型已绑定的角色")
	}
	for _, group := range policy.Groups {
		for _, condition := range group.Conditions {
			if err := ValidateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
				return invalid("invalid_role_appearance_condition", "角色出现条件须使用此工作项类型公开可读的布尔或单选字段及有效选项")
			}
		}
	}
	return nil
}

func RewriteRoleAppearancePolicies(policies map[string]RoleAppearancePolicy, rewrite func(kind, id string) string) map[string]RoleAppearancePolicy {
	if len(policies) == 0 {
		return nil
	}
	result := make(map[string]RoleAppearancePolicy, len(policies))
	for _, roleID := range slices.Sorted(maps.Keys(policies)) {
		policy := policies[roleID]
		policy.Groups = slices.Clone(policy.Groups)
		for i := range policy.Groups {
			group := &policy.Groups[i]
			group.Conditions = RewriteRuleFieldConditions(group.Conditions, rewrite)
		}
		result[rewrite(ProjectDefinitionRole, roleID)] = policy
	}
	return result
}

func NormalizeRoleDefaultRules(rules []RoleDefaultRule) error {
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
		if err := NormalizeRuleFieldConditions(rule.Conditions, "invalid_role_default_condition", "角色默认人员规则须使用有效的单选选项标识"); err != nil {
			return err
		}
	}
	return nil
}

func ValidateRoleDefaultBusinessLineModes(modes map[string]string) error {
	if len(modes) > 80 {
		return InvalidRoleDefaultBusinessLineMode()
	}
	for roleID, mode := range modes {
		if !configIdentifier.MatchString(roleID) || !ValidRoleDefaultBusinessLineMode(mode) {
			return InvalidRoleDefaultBusinessLineMode()
		}
	}
	return nil
}

func ValidRoleDefaultBusinessLineMode(mode string) bool {
	return mode == RoleDefaultBusinessLineNearest || mode == RoleDefaultBusinessLineUnion
}

func InvalidRoleDefaultBusinessLineMode() error {
	return invalid("invalid_role_default_business_line_mode", "默认人员的业务线规则须使用已绑定角色。只有多人角色可选择合并人员")
}

func ValidateRoleDefaultRule(rule RoleDefaultRule, kind ProjectWorkItemType, fields map[string]ProjectField, workflows map[string]ProjectWorkflow, bound, restricted, roles map[string]bool) error {
	if !roles[rule.RoleID] {
		return invalid("invalid_role_default_rule", "角色默认人员规则须使用此工作项类型已绑定的角色")
	}
	if rule.WorkflowID != "" && (workflows[rule.WorkflowID].ID == "" || !slices.Contains(kind.WorkflowIDs, rule.WorkflowID)) {
		return invalid("invalid_role_default_rule", "角色默认人员规则须使用此工作项类型已绑定的流程")
	}
	for _, condition := range rule.Conditions {
		if err := ValidateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
			return invalid("invalid_role_default_condition", "角色默认人员规则须使用此工作项类型公开可读的布尔或单选字段及有效选项")
		}
	}
	return nil
}

func RewriteRoleDefaultRules(rules []RoleDefaultRule, rewrite func(kind, id string) string) []RoleDefaultRule {
	result := slices.Clone(rules)
	for i := range result {
		rule := &result[i]
		rule.RoleID = rewrite(ProjectDefinitionRole, rule.RoleID)
		rule.WorkflowID = rewrite(ProjectDefinitionWorkflow, rule.WorkflowID)
		rule.Conditions = RewriteRuleFieldConditions(rule.Conditions, rewrite)
	}
	return result
}

func RewriteRoleDefaultBusinessLineModes(modes map[string]string, rewrite func(kind, id string) string) map[string]string {
	if len(modes) == 0 {
		return nil
	}
	result := make(map[string]string, len(modes))
	for _, roleID := range slices.Sorted(maps.Keys(modes)) {
		result[rewrite(ProjectDefinitionRole, roleID)] = modes[roleID]
	}
	return result
}

func NormalizeWorkflowSelectionRules(rules []WorkflowSelectionRule) error {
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
		if err := NormalizeRuleFieldConditions(rule.Conditions, "invalid_workflow_selection_condition", "流程选择规则须使用有效的单选选项标识"); err != nil {
			return err
		}
	}
	return nil
}

func NormalizeRuleFieldConditions(conditions []ProjectFormCondition, code, invalidOptionMessage string) error {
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

func ValidateWorkflowSelectionRule(rule WorkflowSelectionRule, kind ProjectWorkItemType, fields map[string]ProjectField, workflows map[string]ProjectWorkflow, bound, restricted map[string]bool) error {
	if workflows[rule.WorkflowID].ID == "" || !slices.Contains(kind.WorkflowIDs, rule.WorkflowID) {
		return invalid("invalid_workflow_selection_rule", "流程选择规则须指向此工作项类型已绑定的流程")
	}
	for _, condition := range rule.Conditions {
		if err := ValidateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
			return invalid("invalid_workflow_selection_condition", "流程选择规则须使用此工作项类型公开可读的布尔或单选字段及有效选项")
		}
		if field := fields[condition.FieldID]; field.Kind == "select" {
			if err := workitemmodel.ValidateFieldValueOptionAvailability(field.AsProjectField(true), nil, condition.Equals); err != nil {
				return err
			}
		}
	}
	return nil
}

func SelectRecordCreationWorkflowForBusinessLine(kind ProjectWorkItemType, explicit string, values map[string]json.RawMessage, businessLineKey string) string {
	if explicit != "" {
		return explicit
	}
	for _, rule := range kind.WorkflowSelectionRules {
		if (rule.BusinessLineKey != "" || len(rule.Conditions) != 0) &&
			workitemmodel.RecordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, values) {
			return rule.WorkflowID
		}
	}
	return kind.DefaultWorkflowID
}

func RewriteWorkflowSelectionRules(rules []WorkflowSelectionRule, rewrite func(kind, id string) string) []WorkflowSelectionRule {
	result := slices.Clone(rules)
	for i := range result {
		rule := &result[i]
		rule.WorkflowID = rewrite(ProjectDefinitionWorkflow, rule.WorkflowID)
		rule.Conditions = sliceOrEmpty(RewriteRuleFieldConditions(rule.Conditions, rewrite))
	}
	return result
}

func RewriteRuleFieldConditions(conditions []ProjectFormCondition, rewrite func(kind, id string) string) []ProjectFormCondition {
	result := slices.Clone(conditions)
	for i := range result {
		condition := &result[i]
		condition.FieldID = rewrite(ProjectDefinitionField, condition.FieldID)
		condition.Equals = slices.Clone(condition.Equals)
	}
	return result
}

func NormalizeNodeAssigneeDefaults(node *ProjectWorkflowNode) error {
	defaults := node.AssigneeDefaults
	if defaults == nil {
		return nil
	}
	if node.Completion == AutomaticNodeCompletion || node.ResourceID != "" ||
		EffectiveNodeAssigneeMode(*node) == NodeAssigneeModeRoleLinked {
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
		if err := NormalizeRuleFieldConditions(rule.Conditions, "invalid_node_assignee_default_condition", "默认人员条件须使用有效的单选选项标识"); err != nil {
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
	if EffectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect {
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

func ValidateNodeAssigneeDefaultConditions(node ProjectWorkflowNode, fields map[string]ProjectField, bound, restricted map[string]bool) error {
	if node.AssigneeDefaults == nil {
		return nil
	}
	for _, rule := range node.AssigneeDefaults.Rules {
		for _, condition := range rule.Conditions {
			if bound == nil {
				edgeCondition := ProjectNodeCondition(condition)
				if err := ValidateProjectNodeConditionReference(&edgeCondition, fields); err != nil {
					return invalid("invalid_node_assignee_default_condition", "默认人员条件须引用已定义的布尔或单选字段及有效值")
				}
			} else if err := ValidateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
				return invalid("invalid_node_assignee_default_condition", "默认人员条件须使用工作项类型公开可读的布尔或单选字段及有效值")
			}
		}
	}
	return nil
}

func RewriteNodeAssigneeDefaults(defaults *NodeAssigneeDefaults, rewrite func(kind, id string) string, roles func([]string) []string) *NodeAssigneeDefaults {
	if defaults == nil {
		return nil
	}
	result := *defaults
	result.Rules = slices.Clone(defaults.Rules)
	for i := range result.Rules {
		rule := &result.Rules[i]
		rule.Conditions = RewriteRuleFieldConditions(rule.Conditions, rewrite)
		rule.RoleIDs = roles(rule.RoleIDs)
	}
	if defaults.Fallback != nil {
		fallback := *defaults.Fallback
		fallback.RoleIDs = roles(fallback.RoleIDs)
		result.Fallback = &fallback
	}
	return &result
}
