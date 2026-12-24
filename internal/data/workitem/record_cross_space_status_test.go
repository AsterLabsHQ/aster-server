package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestCrossSpaceStatusWriteMatchesOnlyCheckedEdge(t *testing.T) {
	tx := &sql.Tx{}
	fromStatus, toStatus := "open", "done"
	configRev := int64(7)
	cause := automationmodel.Cause{ProjectID: "source", RunID: "origin"}
	write := &workitemtx.CrossSpaceStatusWriteInput{
		Tx: tx, JobID: "job", TenantID: "tenant", ProjectID: "target", RecordID: "receiver",
		WorkflowID: "workflow", FromStatus: fromStatus, ToStatus: toStatus,
		ConfigRevision: configRev, Revision: 6,
		Cause: workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID},
	}
	actor := workitembiz.Actor{SystemTenantID: "tenant"}
	ctx := automationtx.WithCause(context.Background(), tx, actor.TenantID(), cause)
	access := recordAccess{tx: tx, actor: actor, projectID: write.ProjectID, writing: true}
	update := recordUpdate{UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{
		Status: &toStatus, Revision: write.Revision, ExpectedConfigRevision: &configRev,
	}}
	if !crossSpaceStatusWriteMatches(write, ctx, access, configRev, write.RecordID, update, false) {
		t.Fatal("checked command rejected its scoped target")
	}
	if crossSpaceStatusWriteMatches(write, ctx, access, 8, write.RecordID, update, false) ||
		crossSpaceStatusWriteMatches(write, ctx, access, configRev, "other", update, false) ||
		crossSpaceStatusWriteMatches(write, ctx, access, configRev, write.RecordID, update, true) {
		t.Fatal("checked command accepted another target, configuration, or dry-run")
	}
	foreign := automationtx.WithCause(ctx, tx, actor.TenantID(), automationmodel.Cause{ProjectID: cause.ProjectID, RunID: "other"})
	if crossSpaceStatusWriteMatches(write, foreign, access, configRev, write.RecordID, update, false) {
		t.Fatal("checked command accepted another cause")
	}
	memberSubject, _ := authz.NewMemberSubject("tenant", "member")
	appSubject, _ := authz.NewInstallationSubject("tenant", "app", "installation")
	for _, mutate := range []func(*recordAccess){
		func(copy *recordAccess) { copy.tx = &sql.Tx{} },
		func(copy *recordAccess) { copy.actor.SystemTenantID = "other" },
		func(copy *recordAccess) { copy.actor = workitembiz.Actor{Subject: memberSubject} },
		func(copy *recordAccess) { copy.actor = workitembiz.Actor{Subject: appSubject} },
		func(copy *recordAccess) { copy.projectID = "other" },
		func(copy *recordAccess) { copy.admin = true },
		func(copy *recordAccess) { copy.projectEditor = true },
		func(copy *recordAccess) { copy.writing = false },
	} {
		copy := access
		mutate(&copy)
		if crossSpaceStatusWriteMatches(write, ctx, copy, configRev, write.RecordID, update, false) {
			t.Fatal("checked command accepted another access")
		}
	}
	for _, mutate := range []func(*recordUpdate){
		func(copy *recordUpdate) { copy.Status = &fromStatus },
		func(copy *recordUpdate) { copy.Revision++ },
		func(copy *recordUpdate) { copy.ExpectedConfigRevision = nil },
		func(copy *recordUpdate) { copy.Title = &toStatus },
		func(copy *recordUpdate) { copy.Values = map[string]json.RawMessage{} },
		func(copy *recordUpdate) { copy.TransitionValues = map[string]json.RawMessage{} },
		func(copy *recordUpdate) { copy.deferRecordAudienceCheck = true },
		func(copy *recordUpdate) { copy.batch = true },
	} {
		copy := update
		mutate(&copy)
		if crossSpaceStatusWriteMatches(write, ctx, access, configRev, write.RecordID, copy, false) {
			t.Fatal("checked command accepted another mutation")
		}
	}
	archivedAt := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	audit := crossSpaceStatusAuditFor(write, "done", &archivedAt, true, cause)
	if audit.RecordRevision != 7 || !audit.ArchivedAt.Equal(archivedAt) || audit.FromStatus != fromStatus || audit.ToStatus != toStatus || audit.ToStatusCategory != "done" {
		t.Fatalf("unexpected audit: %+v", audit)
	}
	noArchive := crossSpaceStatusAuditFor(write, "done", &archivedAt, false, cause)
	if !noArchive.ArchivedAt.IsZero() {
		t.Fatal("non-archiving transition populated ArchivedAt")
	}
}
