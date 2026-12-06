package store

import (
	"database/sql"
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

func TestCrossSpaceNodeSyncAuditAuthority(t *testing.T) {
	record := eventResource{Type: "work_item", ID: "item", Revision: 12}
	plan := eventResource{Type: "work_item_plan", ID: "item", Revision: 3}
	attempt := recordNodeAttemptRef{NodeID: "review", Attempt: 2}
	tx := &sql.Tx{}
	actor := Principal{TenantID: "tenant"}
	scope := crossSpaceNodeAssignmentWrite{
		tx: tx, job: crossSpaceSyncJob{ID: "job", TenantID: actor.TenantID, TargetProjectID: "target", TargetRecordID: record.ID},
		nodeID: "review", workflowID: "workflow", before: []string{"old"}, members: []string{"new"},
		initialRecordRevision: record.Revision - 1, planRevision: plan.Revision, membersChanged: true,
	}
	audit := scope.audit()
	audit.revoked = []recordNodeAttemptRef{attempt}
	check := func(eventType string, resource eventResource, data any, want bool) {
		t.Helper()
		if got := audit.matches(tx, actor, "target", eventType, resource, data, nil, automationCause{}); got != want {
			t.Errorf("%s scope allowed = %v, want %v", eventType, got, want)
		}
	}
	roster := map[string]any{
		"nodeId": "review", "workflowId": "workflow", "previousMemberIds": []string{"old"}, "memberIds": []string{"new"},
	}
	check(recordNodeAssigneesChangedEvent, record, roster, true)
	roster["memberIds"] = []string{"unapproved"}
	check(recordNodeAssigneesChangedEvent, record, roster, false)
	check(recordRolesChangedEvent, record, map[string][]string{"roleIds": {"lead"}}, false)
	check("work_item.node_confirmations_revoked", record, map[string][]recordNodeAttemptRef{"attempts": {attempt}}, true)
	check("work_item.node_confirmations_revoked", record,
		map[string][]recordNodeAttemptRef{"attempts": {{NodeID: "other", Attempt: 2}}}, false)
	check("work_item.plan_updated", plan, map[string]any{"planRevision": int64(3), "recordRevision": int64(12)}, true)
	check("work_item.plan_updated", plan, map[string]any{"planRevision": int64(3), "recordRevision": int64(11)}, false)
	check("work_item.plan_updated", record, map[string]any{"planRevision": int64(3), "recordRevision": int64(12)}, false)
	check("work_item.updated", record, nil, false)

	audit.command.roleID = "lead"
	check(recordRolesChangedEvent, record, map[string][]string{"roleIds": {"lead"}}, true)
	check(recordRolesChangedEvent, record, map[string][]string{"roleIds": {"lead", "other"}}, false)
	audit.refill = &crossSpaceAssigneeRefill{
		nodeID: "handoff", workflowID: "workflow", revision: record.Revision, memberIDs: []string{"new"},
	}
	check(recordNodeAssigneesChangedEvent, record, map[string]any{
		"nodeId": "handoff", "workflowId": "workflow", "previousMemberIds": []string{}, "memberIds": []string{"new"},
	}, true)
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
