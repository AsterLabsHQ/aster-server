package crossspacecontract

import (
	"encoding/json"
	"testing"
)

func TestCrossSpaceNodeSyncMilestoneScheduleShape(t *testing.T) {
	source := CrossSpaceNodeSyncNodeRef{WorkflowID: "delivery", NodeID: "review"}
	target := CrossSpaceNodeSyncNodeRef{WorkflowID: "production", NodeID: "ship"}
	grant := CrossSpaceNodeSyncGrant{Scopes: []CrossSpaceNodeSyncGrantScope{{
		CrossSpaceNodeSyncGrantNode: CrossSpaceNodeSyncGrantNode{CrossSpaceNodeSyncNodeRef: source, IncludeSchedule: true},
		Assignment:                  CrossSpaceNodeSyncAssignment{Mode: "direct", Milestone: true},
	}}}
	rule := CrossSpaceNodeSyncRule{Source: source, Target: target, Mode: CrossSpaceNodeSyncAssigneesAndSchedule}
	catalog := NodeSyncCatalog{ByRef: map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode{
		target: {AssigneeMode: "direct"},
	}}
	if _, allowed := CrossSpaceNodeSyncRuleTarget(rule, grant, catalog); allowed {
		t.Fatal("an ordinary target accepted a milestone schedule")
	}
	rule.Mode = CrossSpaceNodeSyncAssignees
	if _, allowed := CrossSpaceNodeSyncRuleTarget(rule, grant, catalog); !allowed {
		t.Fatal("different date shapes should still allow assignee synchronization")
	}
	rule.Mode = CrossSpaceNodeSyncAssigneesAndSchedule
	catalog.ByRef[target] = CrossSpaceNodeSyncCatalogNode{AssigneeMode: "direct", Milestone: true,
		Assignment: CrossSpaceNodeSyncAssignment{Mode: "direct", Milestone: true}}
	if assignment, allowed := CrossSpaceNodeSyncRuleTarget(rule, grant, catalog); !allowed || !assignment.Milestone {
		t.Fatalf("milestone source and target should allow due-date synchronization: %+v", assignment)
	}
}

func TestCrossSpaceNodeSyncJobOmitsRawNodeData(t *testing.T) {
	estimate := 60
	snapshot := NodeSyncSnapshot{
		FlowRevision: 4, Phase: "active", Attempt: 1, MemberDigest: "membership-fingerprint", ScheduleDigest: "schedule-fingerprint", PlanRevision: 7,
		MemberIDs: []string{"private-member"}, Schedule: &NodeSyncSchedule{EstimateMinutes: &estimate},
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
