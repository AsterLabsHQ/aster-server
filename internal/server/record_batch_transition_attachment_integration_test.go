package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordBatchTransitionAttachmentClaimsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(db, workitemdata.WithFileStore(store))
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
	create := func(title string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", WorkflowID: "hotfix", Title: title,
			RoleAssignments: map[string][]string{"qa": {qa.MemberID}}}, "")
		must(t, err)
		return item
	}
	left, right := create("第一条缺陷"), create("第二条缺陷")
	const field = "evidence"
	const status = "closed"
	leftBody, rightBody := []byte("左侧验证材料"), []byte("右侧验证材料")
	leftFile := uploadAPITestAttachment(t, db, store, world, qa, project.ID, "left.txt", leftBody)
	differentUploader := uploadAPITestAttachment(t, db, store, world, owner, project.ID, "owner.txt", []byte("另一上传人"))
	expiresBeforeApply := uploadAPITestAttachment(t, db, store, world, qa, project.ID, "stale.txt", rightBody)
	validRight := uploadAPITestAttachment(t, db, store, world, qa, project.ID, "right.txt", rightBody)
	input := func(leftAttachment, rightAttachment string) workitembiz.RecordBatchTransitionInput {
		t.Helper()
		return workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Items: []workitemdata.RecordBatchTransitionItem{
			{ID: left.ID, Revision: currentWorkItemRevision(t, world, qa, project.ID, left.ID), Status: status, TransitionValues: map[string]json.RawMessage{field: attachmentFieldValue(t, leftAttachment)}},
			{ID: right.ID, Revision: currentWorkItemRevision(t, world, qa, project.ID, right.ID), Status: status, TransitionValues: map[string]json.RawMessage{field: attachmentFieldValue(t, rightAttachment)}},
		}}
	}
	assertUnchanged := func() {
		t.Helper()
		var claims, changes int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM record_file_bindings WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.status_changed')`,
			owner.TenantID, project.ID).Scan(&claims, &changes))
		if claims != 0 || changes != 0 {
			t.Fatalf("preflight or failed apply left attachment claims (%d) or status events (%d)", claims, changes)
		}
		for _, original := range []workitemmodel.Record{left, right} {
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
		if preview.CanApply || preview.PreviewHash != "" || !slices.ContainsFunc(preview.Items, func(item workitemdata.RecordBatchUpdatePreviewItem) bool {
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
	_, err = db.ExecContext(ctx, `UPDATE file_uploads
		SET created_at=statement_timestamp()-interval '25 hours', expires_at=statement_timestamp()-interval '1 hour'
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
		item workitemmodel.Record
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
