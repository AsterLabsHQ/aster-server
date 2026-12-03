package store_test

import (
	"context"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

const unrelatedNodeFixtureRevision store.RecordNodeRevision = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

type nodeRevisionReader interface {
	RecordNodeFlow(context.Context, store.Principal, string, string) (store.RecordNodeFlow, error)
}

func nodeActionFixtureRevision(t *testing.T, repo nodeRevisionReader, actor store.Principal, projectID, recordID, nodeID string) store.RecordNodeRevision {
	t.Helper()
	flow, err := repo.RecordNodeFlow(t.Context(), actor, projectID, recordID)
	must(t, err)
	revision := requireNodeState(t, flow, nodeID, "active").ActionRevision
	if !revision.Valid() {
		t.Fatalf("fixture has no action revision for %s / %s and member %s", recordID, nodeID, actor.MemberID)
	}
	return revision
}

func nodeAssigneeFixtureRevision(t *testing.T, repo nodeRevisionReader, actor store.Principal, projectID, recordID, nodeID, roleID string) store.RecordNodeRevision {
	t.Helper()
	flow, err := repo.RecordNodeFlow(t.Context(), actor, projectID, recordID)
	must(t, err)
	index := slices.IndexFunc(flow.Nodes, func(node store.RecordNode) bool { return node.NodeID == nodeID })
	if index < 0 {
		t.Fatalf("fixture has no node %s in work item %s", nodeID, recordID)
	}
	node := flow.Nodes[index]
	revision := node.AssigneeRevision
	if roleID != "" {
		revision = node.LinkedRoleRevisions[roleID]
	}
	if !revision.Valid() {
		t.Fatalf("fixture has no assignee revision for %s / %s and member %s", recordID, nodeID, actor.MemberID)
	}
	return revision
}
