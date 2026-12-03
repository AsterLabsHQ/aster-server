package store

import (
	"context"
	"errors"
	"slices"
)

func projectRecordNodeMutationRevisions(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot,
	result *RecordNodeFlow,
) error {
	byID := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	var mayMutateReviewElements bool
	if access.admin && !access.actor.IsApplication() && record.ArchivedAt == nil && result.State == nodeActive {
		denied := recordLifecycleTopologyAuthorityRequired()
		err := requireCompleteProjectTenantAdmin(ctx, access.tx, access.actor, false, denied)
		if err != nil && !errors.Is(err, denied) {
			return err
		}
		mayMutateReviewElements = err == nil
	}
	var requests []recordNodeRevisionRequest
	for _, projected := range result.Nodes {
		node := byID[projected.NodeID]
		requests = append(requests, projectedReviewNodeRevisionRequests(access, record, node, projected, mayMutateReviewElements)...)
		if projected.CanEditAssignees {
			if projected.AssigneeMode != NodeAssigneeModeRoleLinked {
				requests = append(requests, nodeAssigneeRevisionRequest(projected.NodeID, projected.Attempt, "", projected.AssignableMemberIDs))
			}
			for _, roleID := range projected.EditableAssigneeRoleIDs {
				requests = append(requests, nodeAssigneeRevisionRequest(projected.NodeID, projected.Attempt, roleID, nil))
			}
		}
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return err
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		node.AssigneeRevision = revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeAssigneeRevision}]
		node.TrimReviewElementRevision = revisions[nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewTrimRevision).recordNodeRevisionKey]
		node.AddReviewElementRevision = revisions[nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewAddRevision).recordNodeRevisionKey]
		node.RaiseReviewIssueRevision = revisions[nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewIssueRevision).recordNodeRevisionKey]
		for _, roleID := range node.EditableAssigneeRoleIDs {
			revision := revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeAssigneeRevision, RoleID: roleID}]
			if revision != "" {
				if node.LinkedRoleRevisions == nil {
					node.LinkedRoleRevisions = make(map[string]RecordNodeRevision)
				}
				node.LinkedRoleRevisions[roleID] = revision
			}
		}
	}
	return nil
}

func projectedReviewNodeRevisionRequests(access recordAccess, record Record, definition ProjectWorkflowNode, node RecordNode, mayMutateReviewElements bool) []recordNodeRevisionRequest {
	if record.ArchivedAt != nil || node.State != nodeActive || access.actor.IsApplication() || (!access.admin && !access.projectEditor) {
		return nil
	}
	// Assignee IDs already contain only eligible editors of this pinned node.
	owner := access.admin || slices.Contains(node.AssigneeIDs, access.actor.MemberID)
	var requests []recordNodeRevisionRequest
	if mayMutateReviewElements {
		requests = append(requests,
			nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewTrimRevision),
			nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewAddRevision))
	}
	if owner && definition.Issues != nil {
		requests = append(requests, nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewIssueRevision))
	}
	return requests
}

// Use the same projected valid candidates as the read-side assignment picker.
func recordNodeRevisionRosterCandidates(ctx context.Context, access recordAccess, record Record, node ProjectWorkflowNode) ([]string, error) {
	var members []string
	if effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleScope {
		members = make([]string, 0)
		for _, roleID := range node.RoleIDs {
			members = append(members, record.RoleAssignments[roleID]...)
		}
	}
	editors, err := recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, members)
	if err != nil {
		return nil, err
	}
	return assignableRecordNodeMembers(node, record.RoleAssignments, editors), nil
}
