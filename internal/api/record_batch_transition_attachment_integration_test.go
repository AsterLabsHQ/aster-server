package api_test

import (
	"encoding/json"
	"net/http"
	"ones.local/backend/internal/definitionkit/configmodel"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/attachmentfixture"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordBatchTransitionAttachmentClaimsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db, domainworkitem.WithFileStore(attachmentfixture.Open(t, nil)))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	qa := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "批量流转附件表单空间")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Fields[1].Kind = "attachment"
	release := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "批量流转附件表单", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, qa.MemberID, "editor")
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	create := func(title string) workitemkit.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemkit.CreateWorkItemInput{TypeID: "bug", WorkflowID: "hotfix", Title: title,
			RoleAssignments: map[string][]string{"qa": {qa.MemberID}}}, "")
		must(t, err)
		return item
	}
	left, right := create("第一条缺陷"), create("第二条缺陷")
	const field = "evidence"
	const status = "closed"
	leftBody, rightBody := []byte("左侧验证材料"), []byte("右侧验证材料")
	leftFile := uploadAPITestAttachment(t, world, qa, project.ID, "left.txt", leftBody)
	differentUploader := uploadAPITestAttachment(t, world, owner, project.ID, "owner.txt", []byte("另一上传人"))
	expiresBeforeApply := uploadAPITestAttachment(t, world, qa, project.ID, "stale.txt", rightBody)
	validRight := uploadAPITestAttachment(t, world, qa, project.ID, "right.txt", rightBody)
	input := func(leftAttachment, rightAttachment string) domainworkitem.RecordBatchTransitionInput {
		t.Helper()
		return domainworkitem.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Items: []domainworkitem.RecordBatchTransitionItem{
			{ID: left.ID, Revision: currentWorkItemRevision(t, world, qa, project.ID, left.ID), Status: status, TransitionValues: map[string]json.RawMessage{field: attachmentFieldValue(t, leftAttachment)}},
			{ID: right.ID, Revision: currentWorkItemRevision(t, world, qa, project.ID, right.ID), Status: status, TransitionValues: map[string]json.RawMessage{field: attachmentFieldValue(t, rightAttachment)}},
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
		for _, original := range []workitemkit.Record{left, right} {
			current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, qa), project.ID, original.ID)
			must(t, err)
			if current.Status != original.Status || current.Revision != original.Revision || current.Values[field] != nil {
				t.Fatalf("preflight or failed apply changed a row: %+v", current)
			}
		}
	}
	for _, rejected := range []string{leftFile.ID, differentUploader.ID} {
		preview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, qa), project.ID, input(leftFile.ID, rejected))
		must(t, err)
		if preview.CanApply || preview.PreviewHash != "" || !slices.ContainsFunc(preview.Items, func(item domainworkitem.RecordBatchUpdatePreviewItem) bool {
			return !item.Allowed && item.Code == "invalid_attachment_reference"
		}) {
			t.Fatalf("preview did not reject a shared upload or another member's upload: %+v", preview)
		}
		assertUnchanged()
	}
	stale := input(leftFile.ID, expiresBeforeApply.ID)
	preview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, qa), project.ID, stale)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("independent per-row files did not pass preflight: %+v", preview)
	}
	assertUnchanged()
	_, err = db.ExecContext(ctx, `UPDATE project_attachments
		SET uploaded_at=statement_timestamp()-interval '25 hours', upload_expires_at=statement_timestamp()-interval '24 hours',
			confirmed_at=statement_timestamp()-interval '25 hours', expires_at=statement_timestamp()-interval '1 hour',
			recycle_at=statement_timestamp()-interval '1 hour'
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, owner.TenantID, project.ID, expiresBeforeApply.ID)
	must(t, err)
	stale.PreviewHash, stale.IdempotencyKey = preview.PreviewHash, "expired-batch-attachment"
	_, err = world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, qa), project.ID, stale)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	assertUnchanged()

	confirmed := input(leftFile.ID, validRight.ID)
	preview, err = world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, qa), project.ID, confirmed)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("corrected per-row files did not pass preflight: %+v", preview)
	}
	confirmed.PreviewHash, confirmed.IdempotencyKey = preview.PreviewHash, "valid-batch-attachments"
	result, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, qa), project.ID, confirmed)
	must(t, err)
	replayed, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, qa), project.ID, confirmed)
	must(t, err)
	if len(result.Items) != 2 || !reflect.DeepEqual(result, replayed) {
		t.Fatalf("batch receipt did not replay its final rows: %+v / %+v", result, replayed)
	}
	for _, row := range []struct {
		item workitemkit.Record
		file workitemfixture.WorkItemAttachment
		body []byte
	}{{left, leftFile, leftBody}, {right, validRight, rightBody}} {
		current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, qa), project.ID, row.item.ID)
		must(t, err)
		if current.Status != status || current.Revision != row.item.Revision+1 {
			t.Fatalf("unexpected work item after attachment transition: %+v", current)
		}
		assertAttachmentIDs(t, current, field, row.file.ID)
		assertAttachmentTestDownload(t, world, qa, project.ID, current.ID, row.file, row.body)
	}
	var emitted int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.status_changed'`, owner.TenantID, project.ID).Scan(&emitted))
	if emitted != 2 {
		t.Fatalf("batch and replay emitted %d status events, want 2", emitted)
	}
}
