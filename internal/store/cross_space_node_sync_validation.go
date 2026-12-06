package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

type crossSpaceNodeSyncCatalog struct {
	revision int64
	nodes    []CrossSpaceNodeSyncCatalogNode
	byRef    map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode
}

func loadCrossSpaceNodeSyncCatalog(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossSpaceNodeSyncCatalog, error) {
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, tenantID, endpoint)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return crossSpaceNodeSyncCatalog{}, nil
	}
	if err != nil {
		return crossSpaceNodeSyncCatalog{}, err
	}
	if kind.Disabled {
		return crossSpaceNodeSyncCatalog{revision: revision}, nil
	}
	resolveProjectNodeResources(&definition)
	roles := indexBy(definition.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	workflows := indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })
	var nodes []CrossSpaceNodeSyncCatalogNode
	byRef := make(map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode)
	for _, workflowID := range kind.WorkflowIDs {
		workflow := workflows[workflowID]
		if workflow.NodeFlow == nil || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, workflowID)) {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Restricted || node.Completion == automaticNodeCompletion {
				continue
			}
			entry := CrossSpaceNodeSyncCatalogNode{
				CrossSpaceNodeSyncNodeRef: CrossSpaceNodeSyncNodeRef{WorkflowID: workflowID, NodeID: node.ID},
				WorkflowName:              workflow.Name, NodeName: node.Name, AssigneeMode: effectiveNodeAssigneeMode(node), Milestone: node.Milestone,
			}
			entry.Assignment.Mode = entry.AssigneeMode
			entry.Assignment.Milestone = node.Milestone
			for _, roleID := range node.RoleIDs {
				role, exists := roles[roleID]
				if exists && slices.Contains(kind.RoleIDs, roleID) {
					entry.Assignment.Roles = append(entry.Assignment.Roles, crossSpaceNodeSyncAssignmentRole{ID: role.ID, Multiple: role.Multiple})
					if entry.AssigneeMode == NodeAssigneeModeRoleLinked {
						entry.TargetRoles = append(entry.TargetRoles, CrossSpaceNodeSyncCatalogRole{ID: role.ID, Name: role.Name, Multiple: role.Multiple})
					}
				}
			}
			if entry.AssigneeMode == NodeAssigneeModeRoleLinked && len(entry.TargetRoles) == 0 {
				continue
			}
			slices.SortFunc(entry.Assignment.Roles, func(a, b crossSpaceNodeSyncAssignmentRole) int { return cmp.Compare(a.ID, b.ID) })
			nodes = append(nodes, entry)
			byRef[entry.CrossSpaceNodeSyncNodeRef] = entry
		}
	}
	slices.SortFunc(nodes, func(a, b CrossSpaceNodeSyncCatalogNode) int {
		return crossspacekit.CompareCrossSpaceNodeSyncRefs(a.CrossSpaceNodeSyncNodeRef, b.CrossSpaceNodeSyncNodeRef)
	})
	return crossSpaceNodeSyncCatalog{revision: revision, nodes: nodes, byRef: byRef}, nil
}

func (catalog crossSpaceNodeSyncCatalog) value() crossspacekit.NodeSyncCatalog {
	return crossspacekit.NodeSyncCatalog{Revision: catalog.revision, Nodes: catalog.nodes, ByRef: catalog.byRef}
}

func crossSpaceNodeSyncGrantCurrent(grant CrossSpaceNodeSyncGrant, catalog crossSpaceNodeSyncCatalog) bool {
	return crossspacekit.CrossSpaceNodeSyncGrantCurrent(grant, catalog.value())
}

func crossSpaceNodeSyncRulesAllowed(rules []CrossSpaceNodeSyncRule, grant CrossSpaceNodeSyncGrant, target crossSpaceNodeSyncCatalog) bool {
	return crossspacekit.CrossSpaceNodeSyncRulesAllowed(rules, grant, target.value())
}
