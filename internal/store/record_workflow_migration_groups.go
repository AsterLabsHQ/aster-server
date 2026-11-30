package store

import (
	"context"
	"encoding/hex"
	"maps"
	"slices"
)

const maxWorkflowMigrationGroupMappings = 4000

const (
	workflowMigrationNodeGroup   = "deleted_node"
	workflowMigrationStatusGroup = "deleted_status"
	workflowMigrationRoleGroup   = "role"
)

type RecordWorkflowMigrationGroupMapping struct {
	GroupID  string `json:"groupId"`
	TargetID string `json:"targetId,omitempty"`
	Complete bool   `json:"complete,omitempty"`
}

type RecordWorkflowMigrationGroup struct {
	ID               string                          `json:"id"`
	Kind             string                          `json:"kind"`
	TypeID           string                          `json:"typeId"`
	SourceWorkflowID string                          `json:"sourceWorkflowId,omitempty"`
	TargetWorkflowID string                          `json:"targetWorkflowId,omitempty"`
	SourceID         string                          `json:"sourceId"`
	SourceName       string                          `json:"sourceName"`
	RecordIDs        []string                        `json:"recordIds"`
	Targets          []RecordWorkflowMigrationOption `json:"targets"`
	CanComplete      bool                            `json:"canComplete,omitempty"`
}

type recordWorkflowMigrationGroups struct {
	items    map[string]*RecordWorkflowMigrationGroup
	mappings map[string]RecordWorkflowMigrationGroupMapping
}

func validateWorkflowMigrationGroupMappings(mappings []RecordWorkflowMigrationGroupMapping) error {
	if len(mappings) > maxWorkflowMigrationGroupMappings {
		return invalid("invalid_workflow_migration_group_mapping", "升级分组数量超出上限")
	}
	seen := make(map[string]bool, len(mappings))
	for _, mapping := range mappings {
		groupID, err := hex.DecodeString(mapping.GroupID)
		if len(mapping.GroupID) != workflowMigrationDigestLength || err != nil || hex.EncodeToString(groupID) != mapping.GroupID || seen[mapping.GroupID] ||
			mapping.Complete == (mapping.TargetID != "") || (mapping.TargetID != "" && !configIdentifier.MatchString(mapping.TargetID)) {
			return invalid("invalid_workflow_migration_group_mapping", "每个升级分组须指定一个有效目标或确认完成")
		}
		seen[mapping.GroupID] = true
	}
	return nil
}

func newRecordWorkflowMigrationGroups(mappings []RecordWorkflowMigrationGroupMapping) *recordWorkflowMigrationGroups {
	return &recordWorkflowMigrationGroups{
		items:    make(map[string]*RecordWorkflowMigrationGroup),
		mappings: indexBy(mappings, func(mapping RecordWorkflowMigrationGroupMapping) string { return mapping.GroupID }),
	}
}

func (groups *recordWorkflowMigrationGroups) list() []RecordWorkflowMigrationGroup {
	result := make([]RecordWorkflowMigrationGroup, 0, len(groups.items))
	for _, id := range slices.Sorted(maps.Keys(groups.items)) {
		result = append(result, *groups.items[id])
	}
	return result
}

func (groups *recordWorkflowMigrationGroups) allMappingsUsed() bool {
	for id := range groups.mappings {
		if groups.items[id] == nil {
			return false
		}
	}
	return true
}

func (groups *recordWorkflowMigrationGroups) requireSharedChoices(groupList []RecordWorkflowMigrationGroup, entries []recordWorkflowMigrationEntry) {
	byRecordID := make(map[string]*recordWorkflowMigrationEntry, len(entries))
	for i := range entries {
		byRecordID[entries[i].item.RecordID] = &entries[i]
	}
	for _, group := range groupList {
		if len(group.RecordIDs) < 2 || groups.mappings[group.ID].GroupID != "" {
			continue
		}
		for _, id := range group.RecordIDs {
			entry := byRecordID[id]
			if len(entry.item.Issues) == 0 {
				entry.issue("workflow_migration_group_mapping_required", "请选择同组工作项共用的升级映射")
			}
		}
	}
}

func (groups *recordWorkflowMigrationGroups) add(entry recordWorkflowMigrationEntry, kind, id, name string,
	targets []RecordWorkflowMigrationOption, canComplete bool) (RecordWorkflowMigrationGroupMapping, error) {
	group := RecordWorkflowMigrationGroup{
		Kind: kind, TypeID: entry.before.TypeID, SourceWorkflowID: entry.before.WorkflowID,
		TargetWorkflowID: entry.item.TargetWorkflowID, SourceID: id, SourceName: name,
		Targets: slices.Clone(targets), CanComplete: canComplete,
	}
	key, err := workflowMigrationHash([5]string{kind, group.TypeID, group.SourceWorkflowID, group.TargetWorkflowID, id})
	if err != nil {
		return RecordWorkflowMigrationGroupMapping{}, err
	}
	existing := groups.items[key]
	if existing == nil {
		group.ID = key
		group.Targets = sliceOrEmpty(group.Targets)
		existing, groups.items[key] = &group, &group
	} else {
		existing.Targets = slices.DeleteFunc(existing.Targets, func(candidate RecordWorkflowMigrationOption) bool {
			return !slices.ContainsFunc(targets, func(target RecordWorkflowMigrationOption) bool { return target.ID == candidate.ID })
		})
		existing.CanComplete = existing.CanComplete && canComplete
	}
	existing.RecordIDs = append(existing.RecordIDs, entry.before.ID)
	return groups.mappings[key], nil
}

func (scope recordWorkflowMigrationScope) applyWorkflowMigrationGroupChoices(ctx context.Context, entry *recordWorkflowMigrationEntry,
	source *recordFlowSnapshot, input RecordWorkflowMigrationRecordInput) (RecordWorkflowMigrationRecordInput, bool, error) {
	groups := scope.groups
	if groups == nil {
		groups = newRecordWorkflowMigrationGroups(nil)
	}
	if entry.flow.NodeFlow == nil {
		if _, valid := workflowMigrationStatus(entry.before, entry.flow, ""); !valid {
			if err := applyWorkflowMigrationStatusGroup(groups, entry, &input); err != nil {
				return input, false, err
			}
		}
	}
	if err := applyWorkflowMigrationRoleGroups(groups, entry, &input); err != nil {
		return input, false, err
	}
	finish, err := scope.applyWorkflowMigrationNodeGroups(ctx, groups, entry, source, &input)
	return input, finish, err
}

func applyWorkflowMigrationStatusGroup(groups *recordWorkflowMigrationGroups, entry *recordWorkflowMigrationEntry,
	input *RecordWorkflowMigrationRecordInput) error {
	before := entry.before
	oldName := before.Status
	if before.Workflow != nil {
		for _, status := range before.Workflow.Statuses {
			if status.ID == before.Status {
				oldName = status.Name
			}
		}
	}
	targets := make([]RecordWorkflowMigrationOption, 0, len(entry.flow.Statuses))
	doneStatuses := []string{}
	for _, status := range entry.flow.Statuses {
		targets = append(targets, RecordWorkflowMigrationOption{ID: status.ID, Name: status.Name})
		if status.Category == "done" {
			doneStatuses = append(doneStatuses, status.ID)
		}
	}
	canComplete := len(doneStatuses) == 1
	choice, err := groups.add(*entry, workflowMigrationStatusGroup, before.Status, oldName, targets, canComplete)
	if err != nil {
		return err
	}
	if choice.Complete {
		if !canComplete {
			entry.issue("invalid_workflow_migration_group_mapping", "请选择目标流程中明确的完成状态")
			return nil
		}
		choice.TargetID = doneStatuses[0]
	}
	if choice.TargetID != "" && input.TargetStatusID != "" && input.TargetStatusID != choice.TargetID {
		entry.issue("invalid_workflow_migration_group_mapping", "同组工作项须使用相同的目标状态")
	}
	if choice.TargetID != "" {
		input.TargetStatusID = choice.TargetID
	}
	return nil
}

func applyWorkflowMigrationRoleGroups(groups *recordWorkflowMigrationGroups, entry *recordWorkflowMigrationEntry,
	input *RecordWorkflowMigrationRecordInput) error {
	roleOptions := indexBy(entry.flow.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	for _, roleID := range slices.Sorted(maps.Keys(entry.before.RoleAssignments)) {
		memberCount := len(entry.before.RoleAssignments[roleID])
		if memberCount == 0 {
			continue
		}
		targets := entry.item.AvailableRoles
		if memberCount > 1 {
			targets = slices.DeleteFunc(slices.Clone(targets), func(target RecordWorkflowMigrationOption) bool {
				return !roleOptions[target.ID].Multiple
			})
		}
		if slices.ContainsFunc(targets, func(target RecordWorkflowMigrationOption) bool { return target.ID == roleID }) {
			continue
		}
		roleName := roleID
		for _, role := range entry.before.RoleDefinitions {
			if role.ID == roleID {
				roleName = role.Name
				break
			}
		}
		choice, err := groups.add(*entry, workflowMigrationRoleGroup, roleID, roleName, targets, false)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(input.RoleMappings, func(mapping RecordWorkflowMigrationRoleMapping) bool { return mapping.SourceRoleID == roleID })
		switch {
		case choice.Complete || (index >= 0 && choice.TargetID != "" && input.RoleMappings[index].TargetRoleID != choice.TargetID):
			entry.issue("invalid_workflow_migration_group_mapping", "同组工作项须使用相同的目标角色")
		case index < 0 && choice.TargetID != "":
			input.RoleMappings = append(slices.Clone(input.RoleMappings), RecordWorkflowMigrationRoleMapping{SourceRoleID: roleID, TargetRoleID: choice.TargetID})
		case index < 0:
			entry.issue("workflow_migration_role_mapping_required", "请选择角色「"+roleName+"」在新流程中的映射")
		}
	}
	return nil
}

func (scope recordWorkflowMigrationScope) applyWorkflowMigrationNodeGroups(ctx context.Context, groups *recordWorkflowMigrationGroups,
	entry *recordWorkflowMigrationEntry, source *recordFlowSnapshot, input *RecordWorkflowMigrationRecordInput) (bool, error) {
	if source == nil || source.NodeFlow == nil || entry.flow.NodeFlow == nil {
		return false, nil
	}
	targetNodes := indexBy(entry.item.TargetNodes, func(target RecordWorkflowMigrationOption) string { return target.ID })
	if !slices.ContainsFunc(source.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return targetNodes[node.ID].ID == "" }) {
		return false, nil
	}
	state, err := loadRecordNodeState(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before.ID, source.NodeFlow.Nodes)
	if err != nil {
		return false, err
	}
	finish := false
	attempts := state.currentAttempts()
	waiting := recordNodeWaitingForStart(*source, state, attempts)
	for _, node := range source.NodeFlow.Nodes {
		index, exists := attempts[node.ID]
		active := exists && state.Attempts[index].State == nodeActive
		if targetNodes[node.ID].ID != "" || (!active && !waiting[node.ID]) {
			continue
		}
		choice, err := groups.add(*entry, workflowMigrationNodeGroup, node.ID, node.Name, entry.item.TargetNodes, true)
		if err != nil {
			return false, err
		}
		mapping := slices.IndexFunc(input.NodeMappings, func(mapping RecordWorkflowMigrationNodeMapping) bool { return mapping.SourceNodeID == node.ID })
		switch {
		case mapping >= 0 && (choice.Complete || (choice.TargetID != "" && input.NodeMappings[mapping].TargetNodeID != choice.TargetID)):
			entry.issue("invalid_workflow_migration_group_mapping", "同组工作项须使用相同的目标节点")
		case choice.Complete:
			finish = true
		case mapping < 0 && choice.TargetID != "":
			input.NodeMappings = append(slices.Clone(input.NodeMappings), RecordWorkflowMigrationNodeMapping{SourceNodeID: node.ID, TargetNodeID: choice.TargetID})
		case mapping < 0:
			entry.issue("workflow_migration_node_mapping_required", "请选择已删除的当前节点「"+node.Name+"」的去向")
		}
	}
	return finish, nil
}
