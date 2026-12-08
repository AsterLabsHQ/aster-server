package store

import (
	"database/sql"
	"testing"
	"time"

	"ones.local/backend/internal/workitemkit"
)

func TestCrossSpaceStatusCommandOnlyAppliesItsCheckedEdge(t *testing.T) {
	tx := &sql.Tx{}
	job := crossSpaceSyncJob{
		ID: "job", TenantID: "tenant", RelationID: "relation", EdgeID: "edge",
		Direction: CrossSpaceSyncSourceToTarget, GrantRevision: 1, RuleRevision: 2,
		SourceEventID: "event", WorkflowRuleID: "rule",
		SourceProjectID: "source", SourceRecordID: "sender", SourceRevision: 3,
		TargetProjectID: "target", TargetRecordID: "receiver", TargetRevision: 4,
	}
	target := crossSpaceSyncRecord{link: crossSpaceLinkRecord{
		CrossSpaceRecordEndpoint: CrossSpaceRecordEndpoint{
			ProjectID: "target", RecordLinkEndpoint: RecordLinkEndpoint{ID: job.TargetRecordID, Status: "open", Revision: 6},
		},
		flowKey: "workflow",
	}, projectRevision: 7}
	edge := CrossSpaceFlowTarget{WorkflowID: "workflow", FromStatusID: "open", ToStatusID: "done"}
	cause := automationCause{ProjectID: "source", RunID: "origin"}
	if _, err := newCrossSpaceStatusWrite(tx, job, edge, target, cause); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*crossSpaceSyncJob){
		func(copy *crossSpaceSyncJob) { copy.EdgeID = "" },
		func(copy *crossSpaceSyncJob) { copy.TargetNodeID = "node" },
		func(copy *crossSpaceSyncJob) { copy.FieldIDs = []string{"field"} },
		func(copy *crossSpaceSyncJob) { copy.TargetRecordID = "different-record" },
	} {
		copy := job
		mutate(&copy)
		if _, err := newCrossSpaceStatusWrite(tx, copy, edge, target, cause); crossSpaceSyncDomainStatus(err) != 403 {
			t.Fatalf("status command accepted another job: %v", err)
		}
	}
}

func TestCrossSpaceStatusAuditOnlyAttestsTheAppliedTransitionAndAutomaticArchive(t *testing.T) {
	tx := &sql.Tx{}
	actor := Principal{TenantID: "tenant"}
	cause := automationCause{ProjectID: "source", RunID: "origin"}
	archivedAt := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	resource := eventResource{Type: "work_item", ID: "record", Revision: 7}
	audit := workItemCrossSpaceAuditAdapter{audit: &workitemkit.CrossSpaceStatusAudit{
		Tx: tx, TenantID: "tenant", ProjectID: "project", JobID: "job",
		RecordID: "record", RecordRevision: 7, FromStatus: "open", ToStatus: "done",
		ArchivedAt: archivedAt, CauseProjectID: cause.ProjectID, CauseRunID: cause.RunID,
	}}
	transition := map[string]any{"previousStatus": "open", "status": "done"}
	archive := map[string]time.Time{"archivedAt": archivedAt}
	if !audit.matches(tx, actor, "project", "work_item.status_changed", resource, transition, nil, cause) ||
		!audit.matches(tx, actor, "project", "work_item.archived", resource, archive, nil, cause) {
		t.Fatal("recorded auto-archive or transition lost its audit proof")
	}
	noArchive := workItemCrossSpaceAuditAdapter{audit: &workitemkit.CrossSpaceStatusAudit{
		Tx: tx, TenantID: "tenant", ProjectID: "project", JobID: "job",
		RecordID: "record", RecordRevision: 7, FromStatus: "open", ToStatus: "done",
		CauseProjectID: cause.ProjectID, CauseRunID: cause.RunID,
	}}
	if noArchive.matches(tx, actor, "project", "work_item.archived", resource, archive, nil, cause) {
		t.Fatal("a non-archiving transition attested an archive")
	}
	wrongTime := map[string]time.Time{"archivedAt": archivedAt.Add(time.Microsecond)}
	wrongEdge := map[string]any{"previousStatus": "queued", "status": "done"}
	wrongRevision := resource
	wrongRevision.Revision++
	if audit.matches(tx, actor, "project", "work_item.archived", resource, wrongTime, nil, cause) ||
		audit.matches(tx, actor, "project", "work_item.status_changed", resource, wrongEdge, nil, cause) ||
		audit.matches(tx, actor, "project", "work_item.archived", wrongRevision, archive, nil, cause) ||
		audit.matches(&sql.Tx{}, actor, "project", "work_item.archived", resource, archive, nil, cause) ||
		audit.matches(tx, actor, "other", "work_item.archived", resource, archive, nil, cause) ||
		audit.matches(tx, actor, "project", "work_item.archived", resource, archive, nil, automationCause{}) ||
		audit.matches(tx, actor, "project", "work_item.status_changed", resource, transition, []RecordHistoryChange{{Field: "value"}}, cause) {
		t.Fatal("the status receipt attested a different event")
	}
}
