package store

import (
	"context"
	"database/sql"
)

type WorkItemActionPolicy struct {
	Create       *WorkItemActionRule `json:"create,omitempty"`
	Update       *WorkItemActionRule `json:"update,omitempty"`
	BatchUpdate  *WorkItemActionRule `json:"batchUpdate,omitempty"`
	Export       *WorkItemActionRule `json:"export,omitempty"`
	Transition   *WorkItemActionRule `json:"transition,omitempty"`
	Archive      *WorkItemActionRule `json:"archive,omitempty"`
	Restore      *WorkItemActionRule `json:"restore,omitempty"`
	Delete       *WorkItemActionRule `json:"delete,omitempty"`
	Recover      *WorkItemActionRule `json:"recover,omitempty"`
	TeamWorkTime *WorkItemActionRule `json:"teamWorkTime,omitempty"`
	TeamWorkload *WorkItemActionRule `json:"teamWorkload,omitempty"`
}

type WorkItemActionRule struct {
	ProjectEditors bool     `json:"projectEditors,omitempty"`
	Creator        bool     `json:"creator,omitempty"`
	Assignees      bool     `json:"assignees,omitempty"`
	Applications   bool     `json:"applications,omitempty"`
	RoleIDs        []string `json:"roleIds,omitempty"`
	GroupIDs       []string `json:"groupIds,omitempty"`
}

func (policy *WorkItemActionPolicy) rules() []*WorkItemActionRule {
	slots := policy.ruleSlots()
	rules := make([]*WorkItemActionRule, 0, len(slots))
	for _, slot := range slots {
		if *slot != nil {
			rules = append(rules, *slot)
		}
	}
	return rules
}

func (policy *WorkItemActionPolicy) ruleSlots() []**WorkItemActionRule {
	return []**WorkItemActionRule{&policy.Create, &policy.Update, &policy.BatchUpdate, &policy.Export,
		&policy.Transition, &policy.Archive, &policy.Restore, &policy.Delete, &policy.Recover,
		&policy.TeamWorkTime, &policy.TeamWorkload}
}

func validateWorkItemActionPolicy(policy *WorkItemActionPolicy) error {
	if policy == nil {
		return nil
	}
	if rule := policy.Create; rule != nil && (rule.Creator || rule.Assignees || len(rule.RoleIDs) != 0) {
		return invalid("invalid_work_item_action_policy", "创建权限只能按项目编辑成员、权限组或应用身份配置")
	}
	for _, rule := range []*WorkItemActionRule{policy.Transition, policy.Archive, policy.Restore} {
		if rule != nil && rule.Applications {
			return invalid("invalid_work_item_action_policy", "流转、归档和恢复操作仅支持成员身份")
		}
	}
	for _, rule := range []*WorkItemActionRule{policy.Delete, policy.Recover} {
		if rule != nil && rule.Applications {
			return invalid("invalid_work_item_action_policy", "删除工作项和从回收站恢复工作项仅支持成员身份")
		}
	}
	if rule := policy.TeamWorkTime; rule != nil && rule.Applications {
		return invalid("invalid_work_item_action_policy", "团队工时汇总仅支持成员身份")
	}
	if rule := policy.TeamWorkload; rule != nil && rule.Applications {
		return invalid("invalid_work_item_action_policy", "团队工作量汇总仅支持成员身份")
	}
	for _, rule := range policy.rules() {
		if rule == nil {
			continue
		}
		if !validDefinitionIDs(rule.RoleIDs, 80) {
			return invalid("invalid_work_item_action_policy", "操作权限角色须使用有效且不重复的标识，最多 80 个")
		}
		if !validDefinitionIDs(rule.GroupIDs, 80) {
			return invalid("invalid_work_item_action_policy", "操作权限组须使用有效且不重复的标识，最多 80 个")
		}
	}
	return nil
}

func validateSpaceActionPolicyGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, config ProjectDefinition) error {
	var groupIDs []string
	visitSpaceActionPolicyGroups(config, func(_ ProjectWorkItemType, ids []string) {
		groupIDs = append(groupIDs, ids...)
	})
	valid, err := validatePermissionGroupReferences(ctx, tx, tenantID, spaceID, groupIDs)
	if err == nil && !valid {
		return invalidSpaceActionPolicyGroupReferences()
	}
	return err
}

func visitSpaceActionPolicyGroups(config ProjectDefinition, visit func(ProjectWorkItemType, []string)) {
	for _, kind := range config.Types {
		if kind.ActionPolicy == nil {
			continue
		}
		for _, rule := range kind.ActionPolicy.rules() {
			if rule == nil {
				continue
			}
			visit(kind, rule.GroupIDs)
		}
	}
}

func invalidSpaceActionPolicyGroupReferences() error {
	return invalid("invalid_work_item_action_policy", "操作权限组须为当前租户的全局组或当前空间的自定义组")
}

func validateWorkItemActionPolicyBindings(policy *WorkItemActionPolicy, boundRoles map[string]bool) error {
	if policy == nil {
		return nil
	}
	for _, rule := range policy.rules() {
		if rule == nil {
			continue
		}
		for _, id := range rule.RoleIDs {
			if !boundRoles[id] {
				return invalid("invalid_work_item_action_policy", "操作权限角色须绑定到该工作项类型")
			}
		}
	}
	return nil
}
