package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
)

// Target snapshots protect the actual value being replaced. Source snapshots
// capture the people who currently qualify as owners under the pinned workflow.
func captureCrossSpaceNodeSyncSnapshot(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	ref CrossSpaceNodeSyncNodeRef, targetRoleID string, includeSchedule, target bool) (crossSpaceNodeSyncSnapshot, error) {
	var snapshot crossSpaceNodeSyncSnapshot
	record, err := findRecord(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return snapshot, err
	}
	if record.WorkflowID != ref.WorkflowID || !record.HasNodeFlow {
		return snapshot, invisibleRecord()
	}
	snapshot.RecordRevision = record.Revision
	revision, flow, err := recordWorkflowMigrationOrigin(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return snapshot, err
	}
	if revision < 1 || flow == nil || flow.NodeFlow == nil {
		return snapshot, invisibleRecord()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == ref.NodeID })
	if index < 0 {
		return snapshot, invisibleRecord()
	}
	node := flow.NodeFlow.Nodes[index]
	if node.Restricted || node.Completion == automaticNodeCompletion {
		return snapshot, invisibleRecord()
	}
	snapshot.FlowRevision = revision
	snapshot.Phase = nodeInactive
	snapshot.Assignment = pinnedCrossSpaceNodeSyncAssignment(node, flow.Roles)
	if target {
		state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, recordID, flow.NodeFlow.Nodes)
		if err != nil {
			return snapshot, err
		}
		current := state.currentAttempts()
		if index, exists := current[node.ID]; exists {
			snapshot.Phase = state.Attempts[index].State
			snapshot.Attempt = state.Attempts[index].Attempt
		} else {
			// Keep the last attempt as an anchor for a returned node still
			// waiting to start its next attempt.
			snapshot.Attempt = state.nextAttempt(node.ID) - 1
			if recordNodeWaitingForStart(*flow, state, current)[node.ID] {
				snapshot.Phase = nodeWaiting
			}
		}
		if !recordNodeAssigneePhaseEditable(node, record, *flow, snapshot.Phase, false) {
			return snapshot, invisibleRecord()
		}
	}

	var explicit []string
	if snapshot.Assignment.Mode != NodeAssigneeModeRoleLinked {
		if targetRoleID != "" {
			return snapshot, invisibleRecord()
		}
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return snapshot, err
		}
		explicit = sets[node.ID]
	}
	switch {
	case target && snapshot.Assignment.Mode == NodeAssigneeModeRoleLinked:
		if !slices.Contains(activeNodeAssigneeRoles(node, record), targetRoleID) {
			return snapshot, invisibleRecord()
		}
		snapshot.MemberIDs = record.RoleAssignments[targetRoleID]
	case target:
		snapshot.MemberIDs = explicit
	default:
		snapshot.sourceNode = node
		snapshot.explicitMembers = explicit
		members, _, err := resolveRecordNodeAssignees(ctx, tx, tenantID, projectID, recordID, record.RoleAssignments, node, explicit)
		if err != nil {
			return snapshot, err
		}
		snapshot.MemberIDs = slices.Collect(maps.Keys(members))
	}
	snapshot.MemberIDs = append([]string{}, snapshot.MemberIDs...)
	slices.Sort(snapshot.MemberIDs)
	snapshot.MemberDigest, err = crossSpaceNodeSyncDigest(snapshot.MemberIDs)
	if err != nil || !includeSchedule {
		return snapshot, err
	}
	settings, err := loadRecordPlanSettings(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return snapshot, err
	}
	snapshot.PlanRevision = settings.Revision
	snapshot.Schedule = crossSpaceNodeSyncReadSchedule(settings.NodeSchedules, node.ID)
	snapshot.ScheduleDigest, err = crossSpaceNodeSyncDigest(snapshot.Schedule)
	return snapshot, err
}

func pinnedCrossSpaceNodeSyncAssignment(node ProjectWorkflowNode, roles []ProjectRoleDefinition) crossSpaceNodeSyncAssignment {
	assignment := crossSpaceNodeSyncAssignment{Mode: effectiveNodeAssigneeMode(node), Milestone: node.Milestone}
	for _, role := range roles {
		if slices.Contains(node.RoleIDs, role.ID) {
			assignment.Roles = append(assignment.Roles, crossSpaceNodeSyncAssignmentRole{ID: role.ID, Multiple: role.Multiple})
		}
	}
	slices.SortFunc(assignment.Roles, func(a, b crossSpaceNodeSyncAssignmentRole) int { return cmp.Compare(a.ID, b.ID) })
	return assignment
}

func crossSpaceNodeSyncReadSchedule(nodes []RecordPlanNodeSchedule, nodeID string) *Schedule {
	for _, entry := range nodes {
		if entry.NodeID == nodeID {
			return &entry.Schedule
		}
	}
	return nil
}

func crossSpaceNodeSyncDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}
