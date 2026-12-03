package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"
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
	command, err := newCrossSpaceStatusWrite(tx, job, edge, target, cause)
	if err != nil {
		t.Fatal(err)
	}
	actor := Principal{TenantID: "tenant"}
	ctx := withAutomationCause(context.Background(), tx, actor.TenantID, cause)
	access := recordAccess{tx: tx, actor: actor, projectID: job.TargetProjectID, writing: true}
	update := recordUpdate{UpdateRecordInput: UpdateRecordInput{
		Status: &edge.ToStatusID, Revision: target.link.Revision, ExpectedConfigRevision: &target.projectRevision,
	}}
	if !command.matches(ctx, access, target.projectRevision, target.link.ID, update, false) {
		t.Fatal("checked command rejected its scoped target")
	}
	if command.matches(ctx, access, 8, target.link.ID, update, false) ||
		command.matches(ctx, access, target.projectRevision, "other", update, false) ||
		command.matches(ctx, access, target.projectRevision, target.link.ID, update, true) {
		t.Fatal("checked command accepted another target, configuration, or dry-run")
	}
	foreign := withAutomationCause(ctx, tx, actor.TenantID, automationCause{ProjectID: cause.ProjectID, RunID: "other"})
	if command.matches(foreign, access, target.projectRevision, target.link.ID, update, false) {
		t.Fatal("checked command accepted another cause")
	}
	for _, mutate := range []func(*recordAccess){
		func(copy *recordAccess) { copy.tx = &sql.Tx{} },
		func(copy *recordAccess) { copy.actor.TenantID = "other" },
		func(copy *recordAccess) { copy.actor.MemberID = "member" },
		func(copy *recordAccess) { copy.actor.InstallationID = "installation" },
		func(copy *recordAccess) { copy.projectID = "other" },
		func(copy *recordAccess) { copy.admin = true },
		func(copy *recordAccess) { copy.projectEditor = true },
		func(copy *recordAccess) { copy.writing = false },
	} {
		copy := access
		mutate(&copy)
		if command.matches(ctx, copy, target.projectRevision, target.link.ID, update, false) {
			t.Fatal("checked command accepted another access")
		}
	}
	for _, mutate := range []func(*recordUpdate){
		func(copy *recordUpdate) { copy.Status = &edge.FromStatusID },
		func(copy *recordUpdate) { copy.Revision++ },
		func(copy *recordUpdate) { copy.ExpectedConfigRevision = nil },
		func(copy *recordUpdate) { copy.Title = &edge.ToStatusID },
		func(copy *recordUpdate) { copy.Values = map[string]json.RawMessage{} },
		func(copy *recordUpdate) { copy.TransitionValues = map[string]json.RawMessage{} },
		func(copy *recordUpdate) { copy.deferRecordAudienceCheck = true },
		func(copy *recordUpdate) { copy.batch = true },
	} {
		copy := update
		mutate(&copy)
		if command.matches(ctx, access, target.projectRevision, target.link.ID, copy, false) {
			t.Fatal("checked command accepted another mutation")
		}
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
	command := crossSpaceStatusWrite{tx: tx, job: crossSpaceSyncJob{
		TenantID: "tenant", TargetProjectID: "project", TargetRecordID: "record", ID: "job",
	}, from: "open", to: "done", revision: 6}
	actor := Principal{TenantID: "tenant"}
	cause := automationCause{ProjectID: "source", RunID: "origin"}
	archivedAt := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	audit := command.audit(&archivedAt, true, cause)
	transition := map[string]any{"previousStatus": "open", "status": "done"}
	archive := map[string]time.Time{"archivedAt": archivedAt}
	if !audit.matches(tx, actor, "project", "work_item.status_changed", audit.record, transition, nil, cause) ||
		!audit.matches(tx, actor, "project", "work_item.archived", audit.record, archive, nil, cause) {
		t.Fatal("recorded auto-archive or transition lost its audit proof")
	}
	noArchive := command.audit(&archivedAt, false, cause)
	if noArchive.matches(tx, actor, "project", "work_item.archived", audit.record, archive, nil, cause) {
		t.Fatal("a non-archiving transition attested an archive")
	}
	wrongTime := map[string]time.Time{"archivedAt": archivedAt.Add(time.Microsecond)}
	wrongEdge := map[string]any{"previousStatus": "queued", "status": "done"}
	wrongRevision := audit.record
	wrongRevision.Revision++
	if audit.matches(tx, actor, "project", "work_item.archived", audit.record, wrongTime, nil, cause) ||
		audit.matches(tx, actor, "project", "work_item.status_changed", audit.record, wrongEdge, nil, cause) ||
		audit.matches(tx, actor, "project", "work_item.archived", wrongRevision, archive, nil, cause) ||
		audit.matches(&sql.Tx{}, actor, "project", "work_item.archived", audit.record, archive, nil, cause) ||
		audit.matches(tx, actor, "other", "work_item.archived", audit.record, archive, nil, cause) ||
		audit.matches(tx, actor, "project", "work_item.archived", audit.record, archive, nil, automationCause{}) ||
		audit.matches(tx, actor, "project", "work_item.status_changed", audit.record, transition, []RecordHistoryChange{{Field: "value"}}, cause) {
		t.Fatal("the status receipt attested a different event")
	}
}
