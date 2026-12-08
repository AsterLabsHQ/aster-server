package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordBatchTransitionAttachmentClaimsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	qa := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "批量流转附件表单空间")
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Revision = 1
	definition.Fields[1].Kind = "attachment"
	release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "批量流转附件表单", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, qa.MemberID, "editor")
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", WorkflowID: "hotfix", Title: title,
			RoleAssignments: map[string][]string{"qa": {qa.MemberID}}}, "")
		must(t, err)
		return item
	}
	left, right := create("第一条缺陷"), create("第二条缺陷")
	const field = "evidence"
	const status = "closed"
	leftBody, rightBody := []byte("左侧验证材料"), []byte("右侧验证材料")
	leftFile := uploadAttachmentTestFile(t, repo, qa, project.ID, "left.txt", leftBody)
	differentUploader := uploadAttachmentTestFile(t, repo, owner, project.ID, "owner.txt", []byte("另一上传人"))
	expiresBeforeApply := uploadAttachmentTestFile(t, repo, qa, project.ID, "stale.txt", rightBody)
	validRight := uploadAttachmentTestFile(t, repo, qa, project.ID, "right.txt", rightBody)
	input := func(leftAttachment, rightAttachment string) store.RecordBatchTransitionInput {
		t.Helper()
		return store.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Items: []store.RecordBatchTransitionItem{
			{ID: left.ID, Revision: currentWorkItemRevision(t, repo, qa, project.ID, left.ID), Status: status, TransitionValues: map[string]json.RawMessage{field: attachmentFieldValue(t, leftAttachment)}},
			{ID: right.ID, Revision: currentWorkItemRevision(t, repo, qa, project.ID, right.ID), Status: status, TransitionValues: map[string]json.RawMessage{field: attachmentFieldValue(t, rightAttachment)}},
		}}
	}
	assertUnchanged := func() {
		t.Helper()
		var claims, changes int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM project_attachments WHERE (tenant_id,project_id)=($1,$2) AND record_id IS NOT NULL),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.status_changed')`,
			owner.TenantID, project.ID).Scan(&claims, &changes))
		if claims != 0 || changes != 0 {
			t.Fatalf("preflight or failed apply left attachment claims (%d) or status events (%d)", claims, changes)
		}
		for _, original := range []store.Record{left, right} {
			current, err := readWorkItemRecord(repo, ctx, qa, project.ID, original.ID)
			must(t, err)
			if current.Status != original.Status || current.Revision != original.Revision || current.Values[field] != nil {
				t.Fatalf("preflight or failed apply changed a row: %+v", current)
			}
		}
	}
	for _, rejected := range []string{leftFile.ID, differentUploader.ID} {
		preview, err := previewWorkItemBatchTransition(repo, ctx, qa, project.ID, input(leftFile.ID, rejected))
		must(t, err)
		if preview.CanApply || preview.PreviewHash != "" || !slices.ContainsFunc(preview.Items, func(item store.RecordBatchUpdatePreviewItem) bool {
			return !item.Allowed && item.Code == "invalid_attachment_reference"
		}) {
			t.Fatalf("preview did not reject a shared upload or another member's upload: %+v", preview)
		}
		assertUnchanged()
	}
	stale := input(leftFile.ID, expiresBeforeApply.ID)
	preview, err := previewWorkItemBatchTransition(repo, ctx, qa, project.ID, stale)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("independent per-row files did not pass preflight: %+v", preview)
	}
	assertUnchanged()
	_, err = db.ExecContext(ctx, `UPDATE project_attachments SET expires_at=uploaded_at+interval '1 microsecond'
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, owner.TenantID, project.ID, expiresBeforeApply.ID)
	must(t, err)
	stale.PreviewHash, stale.IdempotencyKey = preview.PreviewHash, "expired-batch-attachment"
	_, err = applyWorkItemBatchTransition(repo, ctx, qa, project.ID, stale)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	assertUnchanged()

	confirmed := input(leftFile.ID, validRight.ID)
	preview, err = previewWorkItemBatchTransition(repo, ctx, qa, project.ID, confirmed)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("corrected per-row files did not pass preflight: %+v", preview)
	}
	confirmed.PreviewHash, confirmed.IdempotencyKey = preview.PreviewHash, "valid-batch-attachments"
	result, err := applyWorkItemBatchTransition(repo, ctx, qa, project.ID, confirmed)
	must(t, err)
	replayed, err := applyWorkItemBatchTransition(repo, ctx, qa, project.ID, confirmed)
	must(t, err)
	if len(result.Items) != 2 || !reflect.DeepEqual(result, replayed) {
		t.Fatalf("batch receipt did not replay its final rows: %+v / %+v", result, replayed)
	}
	for _, row := range []struct {
		item store.Record
		file workitemfixture.WorkItemAttachment
		body []byte
	}{{left, leftFile, leftBody}, {right, validRight, rightBody}} {
		current, err := readWorkItemRecord(repo, ctx, qa, project.ID, row.item.ID)
		must(t, err)
		if current.Status != status || current.Revision != row.item.Revision+1 {
			t.Fatalf("unexpected work item after attachment transition: %+v", current)
		}
		assertAttachmentIDs(t, current, field, row.file.ID)
		assertAttachmentTestDownload(t, repo, qa, project.ID, current.ID, row.file, row.body)
	}
	var emitted int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.status_changed'`, owner.TenantID, project.ID).Scan(&emitted))
	if emitted != 2 {
		t.Fatalf("batch and replay emitted %d status events, want 2", emitted)
	}
}
