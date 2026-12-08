package store

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/crossspacekit"
)

func TestCrossSpaceNodeSyncMilestoneScheduleShape(t *testing.T) {
	source := CrossSpaceNodeSyncNodeRef{WorkflowID: "delivery", NodeID: "review"}
	target := CrossSpaceNodeSyncNodeRef{WorkflowID: "production", NodeID: "ship"}
	grant := CrossSpaceNodeSyncGrant{Scopes: []crossSpaceNodeSyncGrantScope{{
		CrossSpaceNodeSyncGrantNode: CrossSpaceNodeSyncGrantNode{CrossSpaceNodeSyncNodeRef: source, IncludeSchedule: true},
		Assignment:                  crossSpaceNodeSyncAssignment{Mode: NodeAssigneeModeDirect, Milestone: true},
	}}}
	rule := CrossSpaceNodeSyncRule{Source: source, Target: target, Mode: CrossSpaceNodeSyncAssigneesAndSchedule}
	catalog := crossSpaceNodeSyncCatalog{byRef: map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode{
		target: {AssigneeMode: NodeAssigneeModeDirect},
	}}
	if _, allowed := crossSpaceNodeSyncRuleTarget(rule, grant, catalog); allowed {
		t.Fatal("an ordinary target accepted a milestone schedule")
	}
	rule.Mode = CrossSpaceNodeSyncAssignees
	if _, allowed := crossSpaceNodeSyncRuleTarget(rule, grant, catalog); !allowed {
		t.Fatal("different date shapes should still allow assignee synchronization")
	}
	rule.Mode = CrossSpaceNodeSyncAssigneesAndSchedule
	catalog.byRef[target] = CrossSpaceNodeSyncCatalogNode{AssigneeMode: NodeAssigneeModeDirect, Milestone: true,
		Assignment: crossSpaceNodeSyncAssignment{Mode: NodeAssigneeModeDirect, Milestone: true}}
	if assignment, allowed := crossSpaceNodeSyncRuleTarget(rule, grant, catalog); !allowed || !assignment.Milestone {
		t.Fatalf("milestone source and target should allow due-date synchronization: %+v", assignment)
	}
}

func TestCrossSpaceNodeSyncJobOmitsRawNodeData(t *testing.T) {
	estimate := 60
	snapshot := crossspacekit.NodeSyncSnapshot{
		FlowRevision: 4, Phase: "active", Attempt: 1, MemberDigest: "membership-fingerprint", ScheduleDigest: "schedule-fingerprint", PlanRevision: 7,
		MemberIDs: []string{"private-member"}, Schedule: &crossspacekit.NodeSyncSchedule{EstimateMinutes: &estimate},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data) != 6 || data["memberDigest"] != snapshot.MemberDigest || data["scheduleDigest"] != snapshot.ScheduleDigest {
		t.Fatalf("unexpected queued node snapshot: %s", raw)
	}
}
