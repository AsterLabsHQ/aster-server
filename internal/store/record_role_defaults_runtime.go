package store

import (
	"context"
	"slices"
)

type recordRoleDefaultsSnapshot struct {
	revision int64
	bindings map[string][]string
}

func (access recordAccess) loadRecordRoleDefaults(ctx context.Context) (*recordRoleDefaultsSnapshot, error) {
	snapshot := access.roleDefaults
	if snapshot.bindings == nil {
		bindings, err := loadProjectRoleDefaultBindings(ctx, access.tx, access.actor.TenantID, access.projectID)
		if err != nil {
			return nil, err
		}
		snapshot.revision = bindings.Revision
		snapshot.bindings = make(map[string][]string, len(bindings.Bindings))
		for _, binding := range bindings.Bindings {
			snapshot.bindings[binding.Key] = binding.MemberIDs
		}
	}
	return snapshot, nil
}

func validateExpectedRoleDefaultsRevision(expected *int64) error {
	if expected != nil && *expected < 0 {
		return invalid("invalid_revision", "预期人员映射修订号须为非负整数")
	}
	return nil
}

func (access recordAccess) checkExpectedRoleDefaultsRevision(ctx context.Context, expected *int64) error {
	if expected == nil {
		return nil
	}
	snapshot, err := access.loadRecordRoleDefaults(ctx)
	if err != nil {
		return err
	}
	if snapshot.revision != *expected {
		return conflict("stale_role_defaults_revision", "项目默认人员映射已更新，请刷新创建表单后重试")
	}
	return nil
}

func (access recordAccess) applyRecordRoleDefaults(ctx context.Context, kind ProjectWorkItemType, explicit map[string][]string, record *Record, businessLineKey string, ancestorRoutingKeys ...string) error {
	if len(kind.RoleDefaultRules) == 0 {
		return nil
	}
	defaults, err := access.loadRecordRoleDefaults(ctx)
	if err != nil {
		return err
	}
	return applyRecordRoleDefaultsFromBindings(kind, explicit, record, defaults.bindings, businessLineKey, ancestorRoutingKeys...)
}

func applyRecordRoleDefaultsFromBindings(kind ProjectWorkItemType, explicit map[string][]string, record *Record, bindings map[string][]string,
	businessLineKey string, ancestorRoutingKeys ...string,
) error {
	roles := indexBy(record.RoleDefinitions, func(role ProjectRoleDefinition) string { return role.ID })
	lineDistance := make(map[string]int, len(ancestorRoutingKeys)+1)
	lineDistance[businessLineKey] = 0
	for i, key := range ancestorRoutingKeys {
		if _, seen := lineDistance[key]; !seen {
			lineDistance[key] = i + 1
		}
	}
	fallbackDistance := len(ancestorRoutingKeys) + 1
	type matchedRoleDefault struct {
		distance int
		people   []string
	}
	matches := make(map[string]matchedRoleDefault, len(roles))
	for _, rule := range kind.RoleDefaultRules {
		_, supplied := explicit[rule.RoleID]
		if _, known := roles[rule.RoleID]; !known || supplied || (rule.WorkflowID != "" && rule.WorkflowID != record.WorkflowID) {
			continue
		}
		mode := kind.RoleDefaultBusinessLineModes[rule.RoleID]
		distance := 0
		if mode == "" {
			if rule.BusinessLineKey != "" && rule.BusinessLineKey != businessLineKey {
				continue
			}
		} else if rule.BusinessLineKey == "" {
			distance = fallbackDistance
		} else {
			var eligible bool
			distance, eligible = lineDistance[rule.BusinessLineKey]
			if !eligible {
				continue
			}
		}
		if !recordCreationRuleMatches(rule.Conditions, "", "", record.Values) {
			continue
		}
		people := bindings[rule.BindingKey]
		if previous, matched := matches[rule.RoleID]; matched {
			if mode == roleDefaultBusinessLineUnion && distance != fallbackDistance && previous.distance != fallbackDistance {
				previous.people = append(previous.people, people...)
				matches[rule.RoleID] = previous
				continue
			}
			if distance >= previous.distance {
				continue
			}
		}
		if mode == roleDefaultBusinessLineUnion {
			people = slices.Clone(people)
		}
		matches[rule.RoleID] = matchedRoleDefault{distance, people}
	}
	for _, role := range record.RoleDefinitions {
		people := matches[role.ID].people
		if len(people) == 0 || (!role.Multiple && len(people) > 1) {
			continue
		}
		if kind.RoleDefaultBusinessLineModes[role.ID] == roleDefaultBusinessLineUnion {
			slices.Sort(people)
			people = slices.Compact(people)
			if len(people) > maxProjectRoleDefaultMembers {
				return invalid("role_default_union_too_large", "合并后的角色默认人员不能超过 50 人")
			}
		}
		if record.RoleAssignments == nil {
			record.RoleAssignments = make(map[string][]string)
		}
		record.RoleAssignments[role.ID] = people
	}
	return nil
}
