package server_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func nodeAssigneeFixtureRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID, nodeID, roleID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := world.Nodes.RecordNodeFlow(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == nodeID })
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
