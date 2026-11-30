package store

import (
	"maps"
	"slices"
)

func planRecordWorkflowMigrationRoles(before Record, target []ProjectRoleDefinition, mappings []RecordWorkflowMigrationRoleMapping) (map[string][]string, []RecordWorkflowMigrationRoleChange, error) {
	oldRoles := indexBy(before.RoleDefinitions, func(role ProjectRoleDefinition) string { return role.ID })
	newRoles := indexBy(target, func(role ProjectRoleDefinition) string { return role.ID })
	bySource := make(map[string]string, len(mappings))
	for _, mapping := range mappings {
		if len(before.RoleAssignments[mapping.SourceRoleID]) == 0 || newRoles[mapping.TargetRoleID].ID == "" || bySource[mapping.SourceRoleID] != "" {
			return nil, []RecordWorkflowMigrationRoleChange{}, invalid("invalid_workflow_migration_role_mapping", "角色映射须连接现有指派与不同来源的有效目标角色")
		}
		bySource[mapping.SourceRoleID] = mapping.TargetRoleID
	}
	result := make(map[string][]string, len(before.RoleAssignments))
	changes := make([]RecordWorkflowMigrationRoleChange, 0, len(before.RoleAssignments))
	for _, sourceID := range slices.Sorted(maps.Keys(before.RoleAssignments)) {
		members := before.RoleAssignments[sourceID]
		if len(members) == 0 {
			continue
		}
		targetID := bySource[sourceID]
		if targetID == "" && newRoles[sourceID].ID != "" {
			targetID = sourceID
		}
		change := RecordWorkflowMigrationRoleChange{
			SourceRoleID: sourceID, SourceName: oldRoles[sourceID].Name, TargetRoleID: targetID,
			TargetName: newRoles[targetID].Name, MemberCount: len(members),
		}
		changes = append(changes, change)
		if targetID != "" {
			result[targetID] = append(result[targetID], members...)
		}
	}
	for id, members := range result {
		slices.Sort(members)
		result[id] = slices.Compact(members)
		if len(result[id]) > 50 || (!newRoles[id].Multiple && len(result[id]) > 1) {
			return nil, changes, invalid("workflow_migration_role_cardinality", "映射后的人员数量超出目标角色限制，请调整角色映射")
		}
	}
	return result, changes, nil
}
