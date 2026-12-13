package workitem

import (
	"context"
	"database/sql"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func TestCrossSpaceNodeCompletionReceiptUsesTheCheckedAttemptAndSuccessors(t *testing.T) {
	tx := &sql.Tx{}
	before := workitembiz.Record{ID: "record", WorkflowID: "flow", Status: "open", Revision: 5}
	job := crossspacemodel.SyncJob{ID: "job", TenantID: "tenant", TargetProjectID: "project", TargetRecordID: before.ID,
		TargetNodeID: "build", TargetNodeAttempt: 3}
	command := crossSpaceNodeCompletion{
		tx: tx, job: job, node: recordNodeAttemptRef{NodeID: "build", Attempt: 3},
		workflowID: before.WorkflowID, recordRevision: before.Revision, cause: automationmodel.Cause{ProjectID: "source", RunID: "r1"},
	}
	actor := workitembiz.Actor{SystemTenantID: job.TenantID}
	ctx := automationtx.WithCause(context.Background(), tx, actor.TenantID(), command.cause)
	access := recordAccess{tx: tx, actor: actor, projectID: job.TargetProjectID, writing: true}
	if !command.matches(ctx, access) {
		t.Fatal("the command did not match its transaction, actor, and target")
	}
	otherTx := access
	otherTx.tx = &sql.Tx{}
	otherRole := access
	otherRole.admin = true
	for _, other := range []recordAccess{otherTx, otherRole} {
		if command.matches(ctx, other) {
			t.Fatal("the command carried into another context")
		}
	}
	foreign := automationtx.WithCause(ctx, tx, actor.TenantID(), automationmodel.Cause{ProjectID: "source", RunID: "other"})
	if command.matches(foreign, access) {
		t.Fatal("the command accepted a different cause")
	}
	after := before
	after.Status, after.Revision = "closed", 6
	state := recordNodeState{Attempts: []configmodel.RecordNodeAttempt{
		{NodeID: "build", Attempt: 3, State: nodeCompleted, SelectedSuccessorIDs: []string{"publish"}},
		{NodeID: "publish", Attempt: 1, State: nodeActive, AutomationCause: automationmodel.Cause{ProjectID: "earlier", RunID: "r2"}},
		{NodeID: "ignored", Attempt: 1, State: "waiting"},
	}}
	mutation := recordNodeMutation{openedFrom: 1, automationCause: command.cause}
	receipt, err := command.completionAudit(before, after, state, mutation)
	if err != nil {
		t.Fatal(err)
	}
	cause := workitemmodel.AutomationCause{ProjectID: command.cause.ProjectID, RunID: command.cause.RunID}
	exact := map[string]any{"nodeId": "build", "workflowId": "flow", "attempt": 3, "selectedSuccessorIds": []string{"publish"}}
	if !receipt.Matches(tx, actor, "project", "work_item.node_completed", receipt.record, exact, nil, cause) {
		t.Fatal("the actual completion did not match")
	}
	exact["selectedSuccessorIds"] = []string{"ignored"}
	if receipt.Matches(tx, actor, "project", "work_item.node_completed", receipt.record, exact, nil, cause) {
		t.Fatal("the completion authorized a different successor")
	}
	activation := map[string]any{"nodeId": "publish", "workflowId": "flow", "attempt": 1}
	activationCause := workitemmodel.AutomationCause{ProjectID: state.Attempts[1].AutomationCause.ProjectID, RunID: state.Attempts[1].AutomationCause.RunID}
	if !receipt.Matches(tx, actor, "project", "work_item.node_activated", receipt.record, activation, nil, activationCause) ||
		receipt.Matches(tx, actor, "project", "work_item.node_activated", receipt.record, activation, nil, cause) {
		t.Fatal("the activation did not enforce its exact prerequisite cause")
	}
	activation["attempt"] = 2
	if receipt.Matches(tx, actor, "project", "work_item.node_activated", receipt.record, activation, nil, activationCause) {
		t.Fatal("the activation proof carried to another attempt")
	}
	status := map[string]any{"previousStatus": "open", "status": "closed"}
	if !receipt.Matches(tx, actor, "project", "work_item.status_changed", receipt.record, status, nil, cause) ||
		receipt.Matches(tx, actor, "project", "work_item.updated", receipt.record, status, nil, cause) {
		t.Fatal("the node receipt did not limit the aggregate status event")
	}
	state.Attempts[0].Attempt = 2
	if _, err := command.completionAudit(before, after, state, mutation); httperr.MapHTTP(err).Status != 403 {
		t.Fatalf("a different persisted node attempt minted the receipt: %v", err)
	}
}

func TestCompletedRecordCauseOnlyReachesItsScopedDeliverableRecheck(t *testing.T) {
	tx := &sql.Tx{}
	actor := workitembiz.Actor{SystemTenantID: "tenant"}
	cause := completedRecordCause{tx: tx, tenantID: "tenant", projectID: "project", recordID: "record",
		cause: automationmodel.Cause{ProjectID: "source", RunID: "origin"}}
	ctx := automationtx.WithCause(context.Background(), tx, actor.TenantID(), cause.cause)
	if !cause.matches(ctx, tx, actor, "project", []string{"record"}) {
		t.Fatal("the exact persisted completion could not pass its cause")
	}
	foreign := automationtx.WithCause(ctx, tx, actor.TenantID(), automationmodel.Cause{ProjectID: "source", RunID: "foreign"})
	if cause.matches(ctx, &sql.Tx{}, actor, "project", []string{"record"}) ||
		cause.matches(foreign, tx, actor, "project", []string{"record"}) ||
		cause.matches(ctx, tx, actor, "other", []string{"record"}) ||
		cause.matches(ctx, tx, actor, "project", []string{"different"}) ||
		cause.matches(ctx, tx, actor, "project", []string{"record", "extra"}) {
		t.Fatal("a foreign deliverable recheck received a completion cause")
	}
}
