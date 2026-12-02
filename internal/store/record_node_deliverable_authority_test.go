package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestDeliverableNodeCompletionBindsCurrentAttempt(t *testing.T) {
	tx := new(sql.Tx)
	access := recordAccess{tx: tx, actor: Principal{TenantID: "tenant"}, projectID: "project"}
	record := Record{ID: "record", WorkflowID: "workflow", Revision: 5}
	current := RecordNodeAttempt{NodeID: "proof", Attempt: 2, State: nodeActive}
	command := deliverableNodeCompletion{
		tx: tx, tenantID: access.actor.TenantID, projectID: access.projectID,
		recordID: record.ID, workflowID: record.WorkflowID, recordRevision: record.Revision,
		attempt: recordNodeAttemptRef{NodeID: current.NodeID, Attempt: current.Attempt},
	}
	for _, test := range []struct {
		name   string
		change func(*recordAccess, *Record, *RecordNodeAttempt)
	}{
		{"transaction", func(access *recordAccess, _ *Record, _ *RecordNodeAttempt) { access.tx = new(sql.Tx) }},
		{"tenant", func(access *recordAccess, _ *Record, _ *RecordNodeAttempt) { access.actor.TenantID = "other" }},
		{"project", func(access *recordAccess, _ *Record, _ *RecordNodeAttempt) { access.projectID = "other" }},
		{"record", func(_ *recordAccess, record *Record, _ *RecordNodeAttempt) { record.ID = "other" }},
		{"workflow", func(_ *recordAccess, record *Record, _ *RecordNodeAttempt) { record.WorkflowID = "other" }},
		{"workflow pin or stale revision", func(_ *recordAccess, record *Record, _ *RecordNodeAttempt) { record.Revision++ }},
		{"node", func(_ *recordAccess, _ *Record, attempt *RecordNodeAttempt) { attempt.NodeID = "other" }},
		{"round", func(_ *recordAccess, _ *Record, attempt *RecordNodeAttempt) { attempt.Attempt++ }},
		{"archived round", func(_ *recordAccess, _ *Record, attempt *RecordNodeAttempt) {
			attempt.ArchivedByWorkflowMigration = true
		}},
		{"invalidated round", func(_ *recordAccess, _ *Record, attempt *RecordNodeAttempt) {
			now := nodeActionTime()
			attempt.InvalidatedAt = &now
		}},
		{"existing vote", func(_ *recordAccess, _ *Record, attempt *RecordNodeAttempt) {
			attempt.Votes = []RecordNodeVote{{MemberID: "member"}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			otherAccess, otherRecord, otherAttempt := access, record, current
			test.change(&otherAccess, &otherRecord, &otherAttempt)
			err := command.finish(otherAccess, otherRecord, &otherAttempt, nil, nodeActionTime())
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "node_attempt_conflict" || otherAttempt.State != nodeActive {
				t.Fatalf("a scope mismatch changed the attempt or returned the wrong error: %+v, %v", otherAttempt, err)
			}
		})
	}
	if err := command.finish(access, record, &current, nil, nodeActionTime()); err != nil || current.State != nodeCompleted {
		t.Fatalf("matching attempt did not complete: %+v, %v", current, err)
	}
	if err := command.finish(access, record, &current, nil, nodeActionTime()); err == nil {
		t.Fatal("the command completed the same round twice")
	}
}

func TestDeliverableNodeEventAuditOnlyAttestsItsCompletionAndActivations(t *testing.T) {
	tx := new(sql.Tx)
	actor := Principal{TenantID: "tenant"}
	const projectID = "project"
	before := Record{ID: "record", WorkflowID: "workflow", Revision: 5, Status: "active"}
	mutation := recordNodeMutation{record: before}
	mutation.record.Status = "done"
	command := deliverableNodeCompletion{
		tx: tx, tenantID: actor.TenantID, projectID: projectID,
		recordID: before.ID, workflowID: before.WorkflowID, recordRevision: before.Revision,
		attempt: recordNodeAttemptRef{NodeID: "proof", Attempt: 2},
	}
	activated := []RecordNodeAttempt{{NodeID: "handoff", Attempt: 1, State: nodeActive}}
	audit := command.completionAudit(before, mutation, activated)
	ctx := withDeliverableNodeAudit(t.Context(), audit)
	completed := map[string]any{"workflowId": before.WorkflowID, "nodeId": "proof", "attempt": 2, "completionTrigger": "deliverables"}
	opened := map[string]any{"workflowId": before.WorkflowID, "nodeId": "handoff", "attempt": 1}
	status := map[string]any{"previousStatus": before.Status, "status": mutation.record.Status}
	assert := func(ctx context.Context, tx *sql.Tx, event string, resource eventResource, data any, allowed bool) {
		t.Helper()
		got, requestID, err := deliverableNodeEventAttribution(ctx, tx, actor, projectID, event, resource, data, principalEventActor(actor), "")
		if !allowed {
			if err == nil {
				t.Fatalf("an unrelated event was attested: %s %v", event, resource)
			}
			return
		}
		if err != nil || got.Kind != "system" || requestID != deliverableAutomaticNodeActorID {
			t.Fatalf("matching event lost automatic provenance: %+v, %q, %v", got, requestID, err)
		}
	}
	assert(ctx, tx, "work_item.node_completed", audit.resource, completed, true)
	assert(ctx, tx, "work_item.node_activated", audit.resource, opened, true)
	assert(ctx, tx, "work_item.status_changed", audit.resource, status, true)
	assert(ctx, tx, "work_item.node_completed", audit.resource, opened, false)
	assert(ctx, new(sql.Tx), "work_item.node_completed", audit.resource, completed, false)
	assert(ctx, tx, "work_item.updated", audit.resource, completed, false)
	assert(ctx, tx, "work_item.node_completed", recordResource(before), completed, false)

	dependent := Record{ID: "dependent", WorkflowID: "next-workflow", Revision: 3}
	wake := withDeliverableNodeWakeAudit(t.Context(), command)
	wake = bindDeliverableWakeActivationAudit(wake, tx, actor, projectID, dependent, activated)
	dependentOpened := map[string]any{"workflowId": dependent.WorkflowID, "nodeId": "handoff", "attempt": 1}
	assert(wake, tx, "work_item.node_activated", recordResource(dependent), dependentOpened, true)
	assert(wake, tx, "work_item.node_completed", recordResource(dependent), completed, false)
	assert(wake, tx, "work_item.node_activated", audit.resource, opened, false)
}
