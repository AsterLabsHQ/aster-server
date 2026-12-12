package definition

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/kernel/configengine"
	"ones.local/backend/internal/platform/errs"
)

// CrossSpaceSyncCatalogs projects published definition facts for synchronization rules.
func CrossSpaceSyncCatalogs() crossspacecontract.SyncCollaborators {
	return crossspacecontract.SyncCollaborators{
		LoadSyncCatalog:     loadCrossSpaceSyncCatalog,
		LoadFlowCatalog:     loadCrossSpaceFlowCatalog,
		LoadNodeSyncCatalog: loadCrossSpaceNodeSyncCatalog,
	}
}

func unavailableCrossSpaceCandidateDefinition(err error) bool {
	return errs.HasCode(err, "space_not_found") || errs.HasCode(err, "project_not_found") ||
		errs.HasCode(err, "cross_space_relation_definition_not_found") || errs.HasCode(err, "work_item_type_disabled")
}

func loadCrossSpaceSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacecontract.CrossSpaceRelationEndpoint) (crossspacecontract.SyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) || (err == nil && kind.Disabled) {
		return crossspacecontract.SyncCatalog{}, nil
	}
	if err != nil {
		return crossspacecontract.SyncCatalog{}, err
	}
	catalog := crossspacecontract.SyncCatalog{Revision: revision}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, id := range kind.WorkflowIDs {
		if len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, id) {
			continue
		}
		if workflow, ok := workflows[id]; ok {
			catalog.Workflows = append(catalog.Workflows, crossspacecontract.CrossSpaceSyncWorkflow{ID: id, Name: workflow.Name})
		}
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	for _, binding := range kind.FieldBindings {
		if binding.HasReadRestrictions() || len(binding.WriteRoleIDs) > 0 || len(binding.WriteGroupIDs) > 0 {
			continue
		}
		field := fields[binding.FieldID]
		if crossspacecontract.IsSyncFieldKind(field.Kind) {
			var options []crossspacecontract.CrossSpaceSyncOption
			if field.Options != nil {
				options = make([]crossspacecontract.CrossSpaceSyncOption, len(field.Options))
				for i, option := range field.Options {
					options[i] = crossspacecontract.CrossSpaceSyncOption(option)
				}
			}
			catalog.Fields = append(catalog.Fields, crossspacecontract.CrossSpaceSyncField{ID: field.ID, Name: field.Name, Kind: field.Kind, Options: options})
		}
	}
	return catalog, nil
}

func loadCrossSpaceFlowCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacecontract.CrossSpaceRelationEndpoint) (crossspacecontract.FlowCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossspacecontract.FlowCatalog{}, nil
	}
	if err != nil {
		return crossspacecontract.FlowCatalog{}, err
	}
	return configengine.ProjectCrossSpaceFlowCatalog(revision, definition, kind, endpoint), nil
}

func loadCrossSpaceNodeSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacecontract.CrossSpaceRelationEndpoint) (crossspacecontract.NodeSyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossspacecontract.NodeSyncCatalog{}, nil
	}
	if err != nil {
		return crossspacecontract.NodeSyncCatalog{}, err
	}
	if kind.Disabled {
		return crossspacecontract.NodeSyncCatalog{Revision: revision}, nil
	}
	configengine.ResolveProjectNodeResources(&definition)
	roles := indexBy(definition.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	workflows := indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })
	catalog := crossspacecontract.NodeSyncCatalog{Revision: revision, ByRef: make(map[crossspacecontract.CrossSpaceNodeSyncNodeRef]crossspacecontract.CrossSpaceNodeSyncCatalogNode)}
	for _, workflowID := range kind.WorkflowIDs {
		workflow := workflows[workflowID]
		if workflow.NodeFlow == nil || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, workflowID)) {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Restricted || node.Completion == configengine.AutomaticNodeCompletion {
				continue
			}
			ref := crossspacecontract.CrossSpaceNodeSyncNodeRef{WorkflowID: workflowID, NodeID: node.ID}
			entry := crossspacecontract.CrossSpaceNodeSyncCatalogNode{
				CrossSpaceNodeSyncNodeRef: ref, WorkflowName: workflow.Name, NodeName: node.Name,
				AssigneeMode: configengine.EffectiveNodeAssigneeMode(node), Milestone: node.Milestone,
			}
			entry.Assignment.Mode = entry.AssigneeMode
			entry.Assignment.Milestone = node.Milestone
			for _, roleID := range node.RoleIDs {
				role, exists := roles[roleID]
				if exists && slices.Contains(kind.RoleIDs, roleID) {
					entry.Assignment.Roles = append(entry.Assignment.Roles, crossspacecontract.CrossSpaceNodeSyncAssignmentRole{ID: role.ID, Multiple: role.Multiple})
					if entry.AssigneeMode == configengine.NodeAssigneeModeRoleLinked {
						entry.TargetRoles = append(entry.TargetRoles, crossspacecontract.CrossSpaceNodeSyncCatalogRole{ID: role.ID, Name: role.Name, Multiple: role.Multiple})
					}
				}
			}
			if entry.AssigneeMode == configengine.NodeAssigneeModeRoleLinked && len(entry.TargetRoles) == 0 {
				continue
			}
			slices.SortFunc(entry.Assignment.Roles, func(a, b crossspacecontract.CrossSpaceNodeSyncAssignmentRole) int { return cmp.Compare(a.ID, b.ID) })
			catalog.Nodes = append(catalog.Nodes, entry)
			catalog.ByRef[ref] = entry
		}
	}
	slices.SortFunc(catalog.Nodes, func(a, b crossspacecontract.CrossSpaceNodeSyncCatalogNode) int {
		return crossspacecontract.CompareCrossSpaceNodeSyncRefs(a.CrossSpaceNodeSyncNodeRef, b.CrossSpaceNodeSyncNodeRef)
	})
	return catalog, nil
}
