package workitem

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestDeliverableNodeCompletionBindsCurrentAttempt(t *testing.T) {
	tx := new(sql.Tx)
	access := recordAccess{tx: tx, actor: workitembiz.Actor{SystemTenantID: "tenant"}, projectID: "project"}
	record := workitembiz.Record{ID: "record", WorkflowID: "workflow", Revision: 5}
	current := configmodel.RecordNodeAttempt{NodeID: "proof", Attempt: 2, State: nodeActive}
	command := deliverableNodeCompletion{
		tx: tx, tenantID: access.actor.TenantID(), projectID: access.projectID,
		recordID: record.ID, workflowID: record.WorkflowID, recordRevision: record.Revision,
		attempt: recordNodeAttemptRef{NodeID: current.NodeID, Attempt: current.Attempt},
	}
	for _, test := range []struct {
		name   string
		change func(*recordAccess, *workitembiz.Record, *configmodel.RecordNodeAttempt)
	}{
		{"transaction", func(access *recordAccess, _ *workitembiz.Record, _ *configmodel.RecordNodeAttempt) {
			access.tx = new(sql.Tx)
		}},
		{"tenant", func(access *recordAccess, _ *workitembiz.Record, _ *configmodel.RecordNodeAttempt) {
			access.actor.SystemTenantID = "other"
		}},
		{"project", func(access *recordAccess, _ *workitembiz.Record, _ *configmodel.RecordNodeAttempt) {
			access.projectID = "other"
		}},
		{"record", func(_ *recordAccess, record *workitembiz.Record, _ *configmodel.RecordNodeAttempt) {
			record.ID = "other"
		}},
		{"workflow", func(_ *recordAccess, record *workitembiz.Record, _ *configmodel.RecordNodeAttempt) {
			record.WorkflowID = "other"
		}},
		{"workflow pin or stale revision", func(_ *recordAccess, record *workitembiz.Record, _ *configmodel.RecordNodeAttempt) { record.Revision++ }},
		{"node", func(_ *recordAccess, _ *workitembiz.Record, attempt *configmodel.RecordNodeAttempt) {
			attempt.NodeID = "other"
		}},
		{"round", func(_ *recordAccess, _ *workitembiz.Record, attempt *configmodel.RecordNodeAttempt) {
			attempt.Attempt++
		}},
		{"archived round", func(_ *recordAccess, _ *workitembiz.Record, attempt *configmodel.RecordNodeAttempt) {
			attempt.ArchivedByWorkflowMigration = true
		}},
		{"invalidated round", func(_ *recordAccess, _ *workitembiz.Record, attempt *configmodel.RecordNodeAttempt) {
			now := nodeActionTime()
			attempt.InvalidatedAt = &now
		}},
		{"existing vote", func(_ *recordAccess, _ *workitembiz.Record, attempt *configmodel.RecordNodeAttempt) {
			attempt.Votes = []configmodel.RecordNodeVote{{MemberID: "member"}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			otherAccess, otherRecord, otherAttempt := access, record, current
			test.change(&otherAccess, &otherRecord, &otherAttempt)
			err := command.finish(otherAccess, otherRecord, &otherAttempt, nil, nodeActionTime())
			var domain *errs.Error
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
	actor := workitembiz.Actor{SystemTenantID: "tenant"}
	const projectID = "project"
	before := workitembiz.Record{ID: "record", WorkflowID: "workflow", Revision: 5, Status: "active"}
	mutation := recordNodeMutation{record: before}
	mutation.record.Status = "done"
	command := deliverableNodeCompletion{
		tx: tx, tenantID: actor.TenantID(), projectID: projectID,
		recordID: before.ID, workflowID: before.WorkflowID, recordRevision: before.Revision,
		attempt: recordNodeAttemptRef{NodeID: "proof", Attempt: 2},
	}
	activated := []configmodel.RecordNodeAttempt{{NodeID: "handoff", Attempt: 1, State: nodeActive}}
	audit := command.completionAudit(before, mutation, activated)
	ctx := workitemtx.WithDeliverableNodeAudit(t.Context(), audit)
	completed := map[string]any{"workflowId": before.WorkflowID, "nodeId": "proof", "attempt": 2, "completionTrigger": "deliverables"}
	opened := map[string]any{"workflowId": before.WorkflowID, "nodeId": "handoff", "attempt": 1}
	status := map[string]any{"previousStatus": before.Status, "status": mutation.record.Status}
	assert := func(ctx context.Context, tx *sql.Tx, event string, resource ProjectEventResource, data any, allowed bool) {
		t.Helper()
		got, requestID, err := workitemtx.DeliverableNodeEventAttribution(ctx, tx, actor.TenantID(), actor.MemberID(), actor.IsApplication(),
			projectID, event, resource, data, eventmodel.ProjectEventActor{Kind: "member"}, "")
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
	assert(ctx, tx, "work_item.node_completed", audit.Resource, completed, true)
	assert(ctx, tx, "work_item.node_activated", audit.Resource, opened, true)
	assert(ctx, tx, "work_item.status_changed", audit.Resource, status, true)
	assert(ctx, tx, "work_item.node_completed", audit.Resource, opened, false)
	assert(ctx, new(sql.Tx), "work_item.node_completed", audit.Resource, completed, false)
	assert(ctx, tx, "work_item.updated", audit.Resource, completed, false)
	assert(ctx, tx, "work_item.node_completed", recordResource(before), completed, false)

	dependent := workitembiz.Record{ID: "dependent", WorkflowID: "next-workflow", Revision: 3}
	wake := workitemtx.WithDeliverableNodeWakeAudit(t.Context(), command.auditScope())
	wake = workitemtx.BindDeliverableWakeActivationAudit(wake, tx, actor.TenantID(), actor.MemberID(), actor.IsApplication(), projectID, dependent, activated)
	dependentOpened := map[string]any{"workflowId": dependent.WorkflowID, "nodeId": "handoff", "attempt": 1}
	assert(wake, tx, "work_item.node_activated", recordResource(dependent), dependentOpened, true)
	assert(wake, tx, "work_item.node_completed", recordResource(dependent), completed, false)
	assert(wake, tx, "work_item.node_activated", audit.Resource, opened, false)
}
