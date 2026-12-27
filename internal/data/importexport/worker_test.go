package importexport_test

import (
	"strings"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestUpdateImportBindsRevisionAndResolvedLoginOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project := createApplicationImportProject(t, world, admin, "更新预览校验")
	for _, member := range []string{"zhou", "chen"} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member, "editor")
		must(t, err)
	}
	login := func(member, name string) {
		t.Helper()
		_, err := world.Identity.SetTenantMemberLogin(ctx, testSubject(admin), member, name)
		must(t, err)
	}
	login("zhou", "import.reader")
	create := func(title string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: title,
		}, "")
		must(t, err)
		return item
	}
	stale, reassigned, unchanged, valid := create("原始标题"), create("指派"), create("不变"), create("可更新")
	actor := importExportActorForTest(t, admin)
	service := world.ImportExport
	session, err := service.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", Mode: "update", FileName: "proof.csv",
		Content: strings.NewReader(strings.Join([]string{
			"__id,__title,__assignees",
			stale.ID + ",原始标题,",
			reassigned.ID + ",,import.reader",
			unchanged.ID + ",不变,",
			valid.ID + ",已更新,",
		}, "\n")),
	})
	must(t, err)
	preview := func() string {
		t.Helper()
		result, err := service.PreviewRecordImport(ctx, actor, project.ID, session.ID)
		must(t, err)
		if result.UpdatableRows != 2 || result.UnchangedRows != 2 || result.ErrorRows != 0 || result.PreviewHash == "" {
			t.Fatalf("unexpected preview: %+v", result)
		}
		return result.PreviewHash
	}
	first := preview()
	login("zhou", "import.original")
	login("chen", "import.reader")
	second := preview()
	if first == second {
		t.Fatal("a new assignee with the same login must change the preview proof")
	}
	_, err = service.ApplyRecordImport(ctx, actor, project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash: second, IdempotencyKey: "approved",
	})
	must(t, err)
	login("chen", "import.replacement")
	login("zhou", "import.reader")
	title := "其他人已编辑"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, stale.ID, workitemtx.UpdateRecordTxInput{
		Revision: stale.Revision, Title: &title,
	})
	must(t, err)
	drainRecordImports(t, ctx, service, 6)
	done, err := service.RecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if done.Status != importexport.RecordImportStatusPartiallySucceeded || done.SkippedRows != 2 ||
		done.FailedRows != 0 || done.UpdatedRows != 1 || done.UnchangedRows != 1 {
		t.Fatalf("unexpected outcomes: %+v", done)
	}
	var skipped int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_import_rows
		WHERE tenant_id=$1 AND project_id=$2 AND import_id=$3::uuid AND execution_status='skipped'
		AND error_code='import_row_changed' AND error_message LIKE '%重新预览%'
		AND preview_target_id IN ($4::uuid, $5::uuid) AND length(preview_digest)=64`,
		admin.TenantID, project.ID, session.ID, stale.ID, reassigned.ID).Scan(&skipped))
	if skipped != 2 {
		t.Fatalf("expected two changed-row diagnostics, got %d", skipped)
	}
	for id, want := range map[string]string{stale.ID: title, reassigned.ID: "指派", unchanged.ID: "不变", valid.ID: "已更新"} {
		item, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		if item.Title != want || len(item.AssigneeIDs) != 0 {
			t.Fatalf("unexpected item after execution: %+v", item)
		}
	}
}
