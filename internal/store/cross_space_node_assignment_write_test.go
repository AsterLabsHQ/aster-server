package store

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/crossspacekit"
)

func TestCrossSpaceNodeAssignmentWriteOwnsItsCheckedRosterAndSchedule(t *testing.T) {
	tx := &sql.Tx{}
	job := crossSpaceSyncJob{
		ID: "job", TenantID: "tenant", RelationID: "relation", EdgeID: "edge",
		Direction: CrossSpaceSyncSourceToTarget, GrantRevision: 1, RuleRevision: 2,
		SourceEventID: "event", WorkflowRuleID: "rule",
		SourceProjectID: "source", SourceRecordID: "sender", SourceRevision: 3,
		TargetProjectID: "target", TargetRecordID: "receiver", TargetRevision: 4,
		NodeSync: &crossSpaceNodeSyncJobData{Target: crossspacekit.NodeSyncSnapshot{FlowRevision: 7, Phase: nodeActive, Attempt: 3}},
	}
	rule := CrossSpaceNodeSyncRule{ID: "rule", Mode: CrossSpaceNodeSyncAssigneesAndSchedule,
		Target: CrossSpaceNodeSyncNodeRef{WorkflowID: "flow", NodeID: "build"}}
	minutes := 50
	source := crossSpaceNodeSyncSnapshot{RecordRevision: 4, MemberIDs: []string{"approved"}, Schedule: &Schedule{EstimateMinutes: &minutes}}
	target := crossSpaceNodeSyncSnapshot{RecordRevision: 5, MemberIDs: []string{"old"}, FlowRevision: 7, Phase: nodeActive, Attempt: 3, PlanRevision: 2}
	record := Record{ID: job.TargetRecordID, Revision: 5, HasNodeFlow: true, WorkflowID: "flow"}
	actor := Principal{TenantID: job.TenantID}
	access := recordAccess{tx: tx, actor: actor, projectID: job.TargetProjectID, writing: true}
	command, err := newCrossSpaceNodeAssignmentWrite(access, job, rule, source, target, record, true, true)
	if err != nil {
		t.Fatal(err)
	}
	source.MemberIDs[0] = "unapproved"
	target.MemberIDs[0] = "different"
	minutes = 900
	if command.members[0] != "approved" || command.before[0] != "old" || *command.schedule.EstimateMinutes != 50 ||
		command.planRevision != 3 || command.attempt != 3 {
		t.Fatal("assignment command did not preserve its checked roster, schedule, or attempt")
	}
	otherTx := access
	otherTx.tx = &sql.Tx{}
	otherPrincipal := access
	otherPrincipal.actor.MemberID = "member"
	otherProject := access
	otherProject.projectID = "source"
	for _, wrong := range []recordAccess{otherTx, otherPrincipal, otherProject} {
		if command.matches(wrong, record, 5) {
			t.Fatal("command accepted another transaction, project, or actor")
		}
	}
	wrongRecord := record
	wrongRecord.ID = "other"
	if command.matches(access, wrongRecord, 5) || command.matches(access, record, 6) {
		t.Fatal("command accepted another record or revision")
	}
	wrongTarget := target
	wrongTarget.Attempt++
	if _, err := newCrossSpaceNodeAssignmentWrite(access, job, rule, source, wrongTarget, record, true, true); crossSpaceSyncDomainStatus(err) != 403 {
		t.Fatalf("a different attempt minted an assignment: %v", err)
	}
	receipt := command.audit()
	resource := eventResource{Type: "work_item_plan", ID: record.ID, Revision: command.planRevision}
	planData := map[string]any{"planRevision": int64(3), "recordRevision": int64(6)}
	if !receipt.matches(tx, actor, "target", "work_item.plan_updated", resource, planData, nil, automationCause{}) ||
		receipt.matches(&sql.Tx{}, actor, "target", "work_item.plan_updated", resource, planData, nil, automationCause{}) ||
		receipt.matches(tx, actor, "source", "work_item.plan_updated", resource, planData, nil, automationCause{}) {
		t.Fatal("plan receipt did not enforce the checked transaction and project")
	}
}
