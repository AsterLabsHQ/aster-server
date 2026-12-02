package store

import (
	"database/sql"
	"testing"
)

func TestCrossSpaceNodeCompletionReceiptUsesTheCheckedAttemptAndSuccessors(t *testing.T) {
	tx := &sql.Tx{}
	before := Record{ID: "record", WorkflowID: "flow", Status: "open", Revision: 5}
	job := crossSpaceSyncJob{ID: "job", TenantID: "tenant", TargetProjectID: "project", TargetRecordID: before.ID,
		TargetNodeID: "build", TargetNodeAttempt: 3}
	command := crossSpaceNodeCompletion{
		tx: tx, job: job, node: recordNodeAttemptRef{NodeID: "build", Attempt: 3},
		workflowID: before.WorkflowID, recordRevision: before.Revision, cause: automationCause{ProjectID: "source", RunID: "r1"},
	}
	actor := Principal{TenantID: job.TenantID, automationCause: command.cause}
	access := recordAccess{tx: tx, actor: actor, projectID: job.TargetProjectID, writing: true}
	if !command.matches(access) {
		t.Fatal("the command did not match its transaction, actor, and target")
	}
	otherTx := access
	otherTx.tx = &sql.Tx{}
	otherRole := access
	otherRole.admin = true
	otherCause := access
	otherCause.actor.automationCause.RunID = "other"
	for _, other := range []recordAccess{otherTx, otherRole, otherCause} {
		if command.matches(other) {
			t.Fatal("the command carried into another context")
		}
	}
	after := before
	after.Status, after.Revision = "closed", 6
	state := recordNodeState{Attempts: []RecordNodeAttempt{
		{NodeID: "build", Attempt: 3, State: nodeCompleted, SelectedSuccessorIDs: []string{"publish"}},
		{NodeID: "publish", Attempt: 1, State: nodeActive, automationCause: automationCause{ProjectID: "earlier", RunID: "r2"}},
		{NodeID: "ignored", Attempt: 1, State: "waiting"},
	}}
	mutation := recordNodeMutation{openedFrom: 1, automationCause: command.cause}
	receipt, err := command.completionAudit(before, after, state, mutation)
	if err != nil {
		t.Fatal(err)
	}
	exact := map[string]any{"nodeId": "build", "workflowId": "flow", "attempt": 3, "selectedSuccessorIds": []string{"publish"}}
	if !receipt.matches(tx, actor, "project", "work_item.node_completed", receipt.record, exact, nil) {
		t.Fatal("the actual completion did not match")
	}
	exact["selectedSuccessorIds"] = []string{"ignored"}
	if receipt.matches(tx, actor, "project", "work_item.node_completed", receipt.record, exact, nil) {
		t.Fatal("the completion authorized a different successor")
	}
	activation := map[string]any{"nodeId": "publish", "workflowId": "flow", "attempt": 1}
	activationActor := actor
	activationActor.automationCause = state.Attempts[1].automationCause
	if !receipt.matches(tx, activationActor, "project", "work_item.node_activated", receipt.record, activation, nil) ||
		receipt.matches(tx, actor, "project", "work_item.node_activated", receipt.record, activation, nil) {
		t.Fatal("the activation did not enforce its exact prerequisite cause")
	}
	activation["attempt"] = 2
	if receipt.matches(tx, activationActor, "project", "work_item.node_activated", receipt.record, activation, nil) {
		t.Fatal("the activation proof carried to another attempt")
	}
	status := map[string]any{"previousStatus": "open", "status": "closed"}
	if !receipt.matches(tx, actor, "project", "work_item.status_changed", receipt.record, status, nil) ||
		receipt.matches(tx, actor, "project", "work_item.updated", receipt.record, status, nil) {
		t.Fatal("the node receipt did not limit the aggregate status event")
	}
	state.Attempts[0].Attempt = 2
	if _, err := command.completionAudit(before, after, state, mutation); crossSpaceSyncDomainStatus(err) != 403 {
		t.Fatalf("a different persisted node attempt minted the receipt: %v", err)
	}
}

func TestCompletedRecordCauseOnlyReachesItsScopedDeliverableRecheck(t *testing.T) {
	tx := &sql.Tx{}
	actor := Principal{TenantID: "tenant", automationCause: automationCause{ProjectID: "source", RunID: "origin"}}
	cause := completedRecordCause{tx: tx, tenantID: "tenant", projectID: "project", recordID: "record", cause: actor.automationCause}
	if !cause.matches(tx, actor, "project", []string{"record"}) {
		t.Fatal("the exact persisted completion could not pass its cause")
	}
	other := actor
	other.automationCause.RunID = "foreign"
	if cause.matches(&sql.Tx{}, actor, "project", []string{"record"}) ||
		cause.matches(tx, other, "project", []string{"record"}) ||
		cause.matches(tx, actor, "other", []string{"record"}) ||
		cause.matches(tx, actor, "project", []string{"different"}) ||
		cause.matches(tx, actor, "project", []string{"record", "extra"}) {
		t.Fatal("a foreign deliverable recheck received a completion cause")
	}
}
