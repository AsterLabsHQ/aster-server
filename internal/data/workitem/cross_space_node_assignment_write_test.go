package workitem

import (
	"database/sql"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func TestCrossSpaceNodeAssignmentWriteOwnsItsCheckedRosterAndSchedule(t *testing.T) {
	tx := &sql.Tx{}
	job := crossspacemodel.SyncJob{
		ID: "job", TenantID: "tenant", RelationID: "relation", EdgeID: "edge",
		Direction: crossspacemodel.CrossSpaceSyncSourceToTarget, GrantRevision: 1, RuleRevision: 2,
		SourceEventID: "event", WorkflowRuleID: "rule",
		SourceProjectID: "source", SourceRecordID: "sender", SourceRevision: 3,
		TargetProjectID: "target", TargetRecordID: "receiver", TargetRevision: 4,
		NodeSync: &crossspacemodel.NodeSyncJobData{Target: crossspacemodel.NodeSyncSnapshot{FlowRevision: 7, Phase: nodeActive, Attempt: 3}},
	}
	rule := crossspacemodel.CrossSpaceNodeSyncRule{ID: "rule", Mode: crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule,
		Target: crossspacemodel.CrossSpaceNodeSyncNodeRef{WorkflowID: "flow", NodeID: "build"}}
	minutes := 50
	source := crossSpaceNodeSyncSnapshot{RecordRevision: 4, MemberIDs: []string{"approved"}, Schedule: &Schedule{EstimateMinutes: &minutes}}
	target := crossSpaceNodeSyncSnapshot{RecordRevision: 5, MemberIDs: []string{"old"}, FlowRevision: 7, Phase: nodeActive, Attempt: 3, PlanRevision: 2}
	record := workitembiz.Record{ID: job.TargetRecordID, Revision: 5, HasNodeFlow: true, WorkflowID: "flow"}
	actor := workitembiz.Actor{SystemTenantID: job.TenantID}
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
	otherActor := access
	memberSubject, _ := authz.NewMemberSubject("tenant", "member")
	otherActor.actor = workitembiz.Actor{Subject: memberSubject}
	otherProject := access
	otherProject.projectID = "source"
	for _, wrong := range []recordAccess{otherTx, otherActor, otherProject} {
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
	if _, err := newCrossSpaceNodeAssignmentWrite(access, job, rule, source, wrongTarget, record, true, true); httperr.MapHTTP(err).Status != 403 {
		t.Fatalf("a different attempt minted an assignment: %v", err)
	}
	receipt := command.audit()
	resource := ProjectEventResource{Type: "work_item_plan", ID: record.ID, Revision: command.planRevision}
	planData := map[string]any{"planRevision": int64(3), "recordRevision": int64(6)}
	if !receipt.Matches(tx, actor, "target", "work_item.plan_updated", resource, planData, nil, workitemmodel.AutomationCause{}) ||
		receipt.Matches(&sql.Tx{}, actor, "target", "work_item.plan_updated", resource, planData, nil, workitemmodel.AutomationCause{}) ||
		receipt.Matches(tx, actor, "source", "work_item.plan_updated", resource, planData, nil, workitemmodel.AutomationCause{}) {
		t.Fatal("plan receipt did not enforce the checked transaction and project")
	}
}

func TestCrossSpaceNodeSyncAuditAuthority(t *testing.T) {
	record := ProjectEventResource{Type: "work_item", ID: "item", Revision: 12}
	plan := ProjectEventResource{Type: "work_item_plan", ID: "item", Revision: 3}
	attempt := recordNodeAttemptRef{NodeID: "review", Attempt: 2}
	tx := &sql.Tx{}
	actor := workitembiz.Actor{SystemTenantID: "tenant"}
	scope := crossSpaceNodeAssignmentWrite{
		tx: tx, job: crossspacemodel.SyncJob{ID: "job", TenantID: actor.TenantID(), TargetProjectID: "target", TargetRecordID: record.ID},
		nodeID: "review", workflowID: "workflow", before: []string{"old"}, members: []string{"new"},
		initialRecordRevision: record.Revision - 1, planRevision: plan.Revision, membersChanged: true,
	}
	audit := scope.audit()
	audit.revoked = []recordNodeAttemptRef{attempt}
	check := func(eventType string, resource ProjectEventResource, data any, want bool) {
		t.Helper()
		if got := audit.Matches(tx, actor, "target", eventType, resource, data, nil, workitemmodel.AutomationCause{}); got != want {
			t.Errorf("%s scope allowed = %v, want %v", eventType, got, want)
		}
	}
	roster := map[string]any{
		"nodeId": "review", "workflowId": "workflow", "previousMemberIds": []string{"old"}, "memberIds": []string{"new"},
	}
	check(recordNodeAssigneesEvent, record, roster, true)
	roster["memberIds"] = []string{"unapproved"}
	check(recordNodeAssigneesEvent, record, roster, false)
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
	check(recordNodeAssigneesEvent, record, map[string]any{
		"nodeId": "handoff", "workflowId": "workflow", "previousMemberIds": []string{}, "memberIds": []string{"new"},
	}, true)
}
