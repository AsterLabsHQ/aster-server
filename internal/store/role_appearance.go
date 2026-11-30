package store

import (
	"maps"
	"slices"
)

const (
	roleAppearanceAlways      = "always"
	roleAppearanceManual      = "manual"
	roleAppearanceConditional = "conditional"
)

type RoleAppearancePolicy struct {
	Mode          string                `json:"mode"`
	AllowOverride bool                  `json:"allowOverride,omitempty"`
	Groups        []RoleAppearanceGroup `json:"groups,omitempty"`
}

type RoleAppearanceGroup struct {
	BusinessLineKey string                 `json:"businessLineKey,omitempty"`
	Conditions      []ProjectFormCondition `json:"conditions,omitempty"`
}

func normalizeRoleAppearancePolicies(policies map[string]RoleAppearancePolicy) error {
	if len(policies) > 80 {
		return invalid("invalid_role_appearance_policy", "每种工作项类型最多配置 80 个角色出现策略")
	}
	for _, roleID := range slices.Sorted(maps.Keys(policies)) {
		policy := policies[roleID]
		if !configIdentifier.MatchString(roleID) || !validRoleAppearanceMode(policy.Mode) {
			return invalid("invalid_role_appearance_policy", "角色出现策略须使用有效角色和出现方式")
		}
		if policy.Mode == roleAppearanceConditional {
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
			if err := normalizeRuleFieldConditions(group.Conditions, "invalid_role_appearance_condition", "角色出现条件须使用有效的单选选项标识"); err != nil {
				return err
			}
		}
	}
	return nil
}

func validRoleAppearanceMode(mode string) bool {
	return mode == roleAppearanceAlways || mode == roleAppearanceManual || mode == roleAppearanceConditional
}

func validateRoleAppearancePolicy(roleID string, policy RoleAppearancePolicy, fields map[string]ProjectField, bound, restricted, roles map[string]bool) error {
	if !roles[roleID] {
		return invalid("invalid_role_appearance_policy", "角色出现策略须使用此工作项类型已绑定的角色")
	}
	for _, group := range policy.Groups {
		for _, condition := range group.Conditions {
			if err := validateProjectFormCondition(&condition, fields, bound, restricted); err != nil {
				return invalid("invalid_role_appearance_condition", "角色出现条件须使用此工作项类型公开可读的布尔或单选字段及有效选项")
			}
		}
	}
	return nil
}

func rewriteRoleAppearancePolicies(policies map[string]RoleAppearancePolicy, rewrite func(kind, id string) string) map[string]RoleAppearancePolicy {
	if len(policies) == 0 {
		return nil
	}
	result := make(map[string]RoleAppearancePolicy, len(policies))
	for _, roleID := range slices.Sorted(maps.Keys(policies)) {
		policy := policies[roleID]
		policy.Groups = slices.Clone(policy.Groups)
		for i := range policy.Groups {
			group := &policy.Groups[i]
			group.Conditions = rewriteRuleFieldConditions(group.Conditions, rewrite)
		}
		result[rewrite(projectDefinitionRole, roleID)] = policy
	}
	return result
}
