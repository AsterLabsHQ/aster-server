package definition

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

// CrossSpaceSyncCatalogs projects published definition facts for synchronization rules.
func CrossSpaceSyncCatalogs() crossspacetx.SyncCollaborators {
	return crossspacetx.SyncCollaborators{
		LoadSyncCatalog:     loadCrossSpaceSyncCatalog,
		LoadFlowCatalog:     loadCrossSpaceFlowCatalog,
		LoadNodeSyncCatalog: loadCrossSpaceNodeSyncCatalog,
	}
}

func unavailableCrossSpaceCandidateDefinition(err error) bool {
	return errs.HasCode(err, "space_not_found") || errs.HasCode(err, "project_not_found") ||
		errs.HasCode(err, "cross_space_relation_definition_not_found") || errs.HasCode(err, "work_item_type_disabled")
}

func loadCrossSpaceSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.SyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) || (err == nil && kind.Disabled) {
		return crossspacemodel.SyncCatalog{}, nil
	}
	if err != nil {
		return crossspacemodel.SyncCatalog{}, err
	}
	catalog := crossspacemodel.SyncCatalog{Revision: revision}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, id := range kind.WorkflowIDs {
		if len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, id) {
			continue
		}
		if workflow, ok := workflows[id]; ok {
			catalog.Workflows = append(catalog.Workflows, crossspacemodel.CrossSpaceSyncWorkflow{ID: id, Name: workflow.Name})
		}
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	for _, binding := range kind.FieldBindings {
		if binding.HasReadRestrictions() || len(binding.WriteRoleIDs) > 0 || len(binding.WriteGroupIDs) > 0 {
			continue
		}
		field := fields[binding.FieldID]
		if crossspacemodel.IsSyncFieldKind(field.Kind) {
			var options []crossspacemodel.CrossSpaceSyncOption
			if field.Options != nil {
				options = make([]crossspacemodel.CrossSpaceSyncOption, len(field.Options))
				for i, option := range field.Options {
					options[i] = crossspacemodel.CrossSpaceSyncOption{ID: option.ID, Label: option.Label}
				}
			}
			catalog.Fields = append(catalog.Fields, crossspacemodel.CrossSpaceSyncField{ID: field.ID, Name: field.Name, Kind: field.Kind, Options: options})
		}
	}
	return catalog, nil
}

func loadCrossSpaceFlowCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.FlowCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossspacemodel.FlowCatalog{}, nil
	}
	if err != nil {
		return crossspacemodel.FlowCatalog{}, err
	}
	return configengine.ProjectCrossSpaceFlowCatalog(revision, definition, kind, endpoint), nil
}

func loadCrossSpaceNodeSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.NodeSyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossspacemodel.NodeSyncCatalog{}, nil
	}
	if err != nil {
		return crossspacemodel.NodeSyncCatalog{}, err
	}
	if kind.Disabled {
		return crossspacemodel.NodeSyncCatalog{Revision: revision}, nil
	}
	configengine.ResolveProjectNodeResources(&definition)
	roles := indexBy(definition.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	workflows := indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })
	catalog := crossspacemodel.NodeSyncCatalog{Revision: revision, ByRef: make(map[crossspacemodel.CrossSpaceNodeSyncNodeRef]crossspacemodel.CrossSpaceNodeSyncCatalogNode)}
	for _, workflowID := range kind.WorkflowIDs {
		workflow := workflows[workflowID]
		if workflow.NodeFlow == nil || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, workflowID)) {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Restricted || node.Completion == configengine.AutomaticNodeCompletion {
				continue
			}
			ref := crossspacemodel.CrossSpaceNodeSyncNodeRef{WorkflowID: workflowID, NodeID: node.ID}
			entry := crossspacemodel.CrossSpaceNodeSyncCatalogNode{
				CrossSpaceNodeSyncNodeRef: ref, WorkflowName: workflow.Name, NodeName: node.Name,
				AssigneeMode: configengine.EffectiveNodeAssigneeMode(node), Milestone: node.Milestone,
			}
			entry.Assignment.Mode = entry.AssigneeMode
			entry.Assignment.Milestone = node.Milestone
			for _, roleID := range node.RoleIDs {
				role, exists := roles[roleID]
				if exists && slices.Contains(kind.RoleIDs, roleID) {
					entry.Assignment.Roles = append(entry.Assignment.Roles, crossspacemodel.CrossSpaceNodeSyncAssignmentRole{ID: role.ID, Multiple: role.Multiple})
					if entry.AssigneeMode == configengine.NodeAssigneeModeRoleLinked {
						entry.TargetRoles = append(entry.TargetRoles, crossspacemodel.CrossSpaceNodeSyncCatalogRole{ID: role.ID, Name: role.Name, Multiple: role.Multiple})
					}
				}
			}
			if entry.AssigneeMode == configengine.NodeAssigneeModeRoleLinked && len(entry.TargetRoles) == 0 {
				continue
			}
			slices.SortFunc(entry.Assignment.Roles, func(a, b crossspacemodel.CrossSpaceNodeSyncAssignmentRole) int { return cmp.Compare(a.ID, b.ID) })
			catalog.Nodes = append(catalog.Nodes, entry)
			catalog.ByRef[ref] = entry
		}
	}
	slices.SortFunc(catalog.Nodes, func(a, b crossspacemodel.CrossSpaceNodeSyncCatalogNode) int {
		return crossspacemodel.CompareCrossSpaceNodeSyncRefs(a.CrossSpaceNodeSyncNodeRef, b.CrossSpaceNodeSyncNodeRef)
	})
	return catalog, nil
}
