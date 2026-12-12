package workitem

import (
	"database/sql"
	"testing"
	"time"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/platform/errs"
)

func TestCrossSpaceStatusCommandOnlyAppliesItsCheckedEdge(t *testing.T) {
	tx := &sql.Tx{}
	job := crossspacecontract.SyncJob{
		ID: "job", TenantID: "tenant", RelationID: "relation", EdgeID: "edge",
		Direction: crossspacecontract.CrossSpaceSyncSourceToTarget, GrantRevision: 1, RuleRevision: 2,
		SourceEventID: "event", WorkflowRuleID: "rule",
		SourceProjectID: "source", SourceRecordID: "sender", SourceRevision: 3,
		TargetProjectID: "target", TargetRecordID: "receiver", TargetRevision: 4,
	}
	target := crossSpaceSyncRecord{link: crossSpaceLinkRecord{
		CrossSpaceRecordEndpoint: crossspacecontract.CrossSpaceRecordEndpoint{
			ProjectID: "target", RecordLinkEndpoint: RecordLinkEndpoint{ID: job.TargetRecordID, Status: "open", Revision: 6},
		},
		flowKey: "workflow",
	}, projectRevision: 7}
	edge := crossspacecontract.CrossSpaceFlowTarget{WorkflowID: "workflow", FromStatusID: "open", ToStatusID: "done"}
	cause := automationcontract.Cause{ProjectID: "source", RunID: "origin"}
	if _, err := newCrossSpaceStatusWrite(tx, job, edge, target, cause); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*crossspacecontract.SyncJob){
		func(copy *crossspacecontract.SyncJob) { copy.EdgeID = "" },
		func(copy *crossspacecontract.SyncJob) { copy.TargetNodeID = "node" },
		func(copy *crossspacecontract.SyncJob) { copy.FieldIDs = []string{"field"} },
		func(copy *crossspacecontract.SyncJob) { copy.TargetRecordID = "different-record" },
	} {
		copy := job
		mutate(&copy)
		if _, err := newCrossSpaceStatusWrite(tx, copy, edge, target, cause); errs.MapHTTP(err).Status != 403 {
			t.Fatalf("status command accepted another job: %v", err)
		}
	}
}

func TestCrossSpaceStatusAuditOnlyAttestsTheAppliedTransitionAndAutomaticArchive(t *testing.T) {
	tx := &sql.Tx{}
	actor := Actor{SystemTenantID: "tenant"}
	cause := workitemcontract.AutomationCause{ProjectID: "source", RunID: "origin"}
	archivedAt := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	resource := ProjectEventResource{Type: "work_item", ID: "record", Revision: 7}
	audit := &workitemcontract.CrossSpaceStatusAudit{
		Tx: tx, TenantID: "tenant", ProjectID: "project", JobID: "job",
		RecordID: "record", RecordRevision: 7, FromStatus: "open", ToStatus: "done",
		ArchivedAt: archivedAt, CauseProjectID: cause.ProjectID, CauseRunID: cause.RunID,
	}
	transition := map[string]any{"previousStatus": "open", "status": "done"}
	archive := map[string]time.Time{"archivedAt": archivedAt}
	if !audit.Matches(tx, actor, "project", "work_item.status_changed", resource, transition, nil, cause) ||
		!audit.Matches(tx, actor, "project", "work_item.archived", resource, archive, nil, cause) {
		t.Fatal("recorded auto-archive or transition lost its audit proof")
	}
	noArchive := &workitemcontract.CrossSpaceStatusAudit{
		Tx: tx, TenantID: "tenant", ProjectID: "project", JobID: "job",
		RecordID: "record", RecordRevision: 7, FromStatus: "open", ToStatus: "done",
		CauseProjectID: cause.ProjectID, CauseRunID: cause.RunID,
	}
	if noArchive.Matches(tx, actor, "project", "work_item.archived", resource, archive, nil, cause) {
		t.Fatal("a non-archiving transition attested an archive")
	}
	wrongTime := map[string]time.Time{"archivedAt": archivedAt.Add(time.Microsecond)}
	wrongEdge := map[string]any{"previousStatus": "queued", "status": "done"}
	wrongRevision := resource
	wrongRevision.Revision++
	if audit.Matches(tx, actor, "project", "work_item.archived", resource, wrongTime, nil, cause) ||
		audit.Matches(tx, actor, "project", "work_item.status_changed", resource, wrongEdge, nil, cause) ||
		audit.Matches(tx, actor, "project", "work_item.archived", wrongRevision, archive, nil, cause) ||
		audit.Matches(&sql.Tx{}, actor, "project", "work_item.archived", resource, archive, nil, cause) ||
		audit.Matches(tx, actor, "other", "work_item.archived", resource, archive, nil, cause) ||
		audit.Matches(tx, actor, "project", "work_item.archived", resource, archive, nil, workitemcontract.AutomationCause{}) ||
		audit.Matches(tx, actor, "project", "work_item.status_changed", resource, transition, []RecordHistoryChange{{Field: "value"}}, cause) {
		t.Fatal("the status receipt attested a different event")
	}
}
