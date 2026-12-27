package importexport_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func assertImportErrorCode(t *testing.T, err error, wantStatus int, wantCode string) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) {
		t.Fatalf("expected *errs.Error (%d %s), got %v", wantStatus, wantCode, err)
	}
	if domain.Status != wantStatus || domain.Code != wantCode {
		t.Fatalf("got error (%d %s: %s), want (%d %s)", domain.Status, domain.Code, domain.Message, wantStatus, wantCode)
	}
}

func drainRecordImports(t *testing.T, ctx context.Context, importer *importexport.Service, maxSteps int) int {
	t.Helper()
	steps := 0
	for range maxSteps {
		worked, err := importer.RunNextRecordImport(ctx)
		must(t, err)
		if !worked {
			return steps
		}
		steps++
	}
	t.Fatalf("record import worker did not finish within %d steps", maxSteps)
	return steps
}

func TestRecordImportSingleItemRowsShareProjectLockOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := definitionActorForTest(admin)
	space, err := world.Definition.CreateSpace(ctx, owner, "Parallel import")
	must(t, err)
	release, err := projectfixture.PublishTemplate(ctx, world.Definition, owner, space.ID, projectfixture.SampleDefinition())
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, owner, configmodel.CreateProjectInput{
		Name: "Parallel import", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	importer := world.ImportExport
	actor := importExportActorForTest(t, admin)
	session, err := importer.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileName: "parallel.csv", Content: strings.NewReader("__title\nImported row\n"),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, actor, project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash: preview.PreviewHash, IdempotencyKey: "shared-project-import",
	})
	must(t, err)
	otherWriter, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer otherWriter.Rollback()
	var projectID string
	must(t, otherWriter.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR SHARE`,
		admin.TenantID, project.ID).Scan(&projectID))

	// Keep the first transaction open for the entire worker execution. An
	// exclusive project lock or any in-place upgrade cannot pass this barrier.
	workerCtx, stopWorker := context.WithTimeout(ctx, 5*time.Second)
	defer stopWorker()
	worked, err := importer.RunNextRecordImport(workerCtx)
	must(t, err)
	if !worked {
		t.Fatal("queued import did not make progress beside a project reader")
	}
	result, err := importer.RecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if result.Status != importexport.RecordImportStatusSucceeded || result.CreatedRows != 1 {
		t.Fatalf("unexpected import result: %+v", result)
	}
}

func TestRecordImportExecutionSharedCreateRecordParityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const editorLogin = "zhou-import-fixture"
	_, err := db.ExecContext(ctx, `UPDATE managed_logins SET login = $1
		WHERE tenant_id = $2 AND user_id = (SELECT user_id FROM tenant_members WHERE (tenant_id,id) = ($2,$3))`,
		editorLogin, editor.TenantID, editor.MemberID)
	must(t, err)
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入创建一致性空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "imp_desc", Key: "imp_desc", Name: "详细描述", Kind: "rich_text"},
		configmodel.ProjectField{ID: "imp_default_score", Key: "imp_default_score", Name: "默认评分", Kind: "number"},
		configmodel.ProjectField{ID: "imp_required_tag", Key: "imp_required_tag", Name: "必填说明", Kind: "text"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "imp_desc"},
		configmodel.ProjectFieldBinding{FieldID: "imp_default_score", DefaultValue: json.RawMessage("42")},
		configmodel.ProjectFieldBinding{FieldID: "imp_required_tag", Required: true},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "导入一致性项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	// 1. Create one work item manually via CreateWorkItem.
	manual, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "bug",
		Title:       "对比一致性工作项",
		AssigneeIDs: []string{editor.MemberID},
		Schedule:    &workitemmodel.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-10"},
		Values: map[string]json.RawMessage{
			"imp_desc":         json.RawMessage(`"检索关键词与摘要对齐验证"`),
			"imp_required_tag": json.RawMessage(`"必须填写"`),
		},
	}, "manual-parity-1")
	must(t, err)

	// 2. Import an identical row + two invalid rows (missing required field, bad date range).
	csvBody := strings.Join([]string{
		"__title,__assignees,__schedule,imp_desc,imp_required_tag",
		"标题,负责人,排期,详细描述,必填说明",
		"对比一致性工作项," + editorLogin + ",2026-12-01 ~ 2026-12-10,检索关键词与摘要对齐验证,必须填写",
		"缺少必填行," + editor.MemberID + ",2026-12-01 ~ 2026-12-10,正文,",
		"排期倒挂行," + editor.MemberID + ",2026-12-15 ~ 2026-12-01,正文,有值",
	}, "\n") + "\n"

	session, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "parity.csv",
		Content:  strings.NewReader(csvBody),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 1 || preview.ErrorRows != 2 || preview.PreviewHash == "" {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	applied, err := importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    preview.PreviewHash,
		IdempotencyKey: "apply-parity-1",
	})
	must(t, err)
	if applied.QueuedAt == nil {
		t.Fatalf("expected queuedAt after apply: %+v", applied)
	}

	drainRecordImports(t, ctx, importer, 5)

	done, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if done.Status != importexport.RecordImportStatusPartiallySucceeded || done.CreatedRows != 1 || done.FailedRows != 2 || done.SkippedRows != 0 {
		t.Fatalf("unexpected final session: %+v", done)
	}

	var importedID string
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows
		WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND row_number = 3`,
		admin.TenantID, project.ID, session.ID).Scan(&importedID))

	imported, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, importedID)
	must(t, err)

	// Verify record attributes, defaults, initial status, assignees, schedule match manual CreateWorkItem.
	if imported.TypeID != manual.TypeID || imported.Title != manual.Title || imported.Status != manual.Status {
		t.Fatalf("record mismatch: imported=(%s,%s,%s) manual=(%s,%s,%s)",
			imported.TypeID, imported.Title, imported.Status, manual.TypeID, manual.Title, manual.Status)
	}
	if string(imported.Values["imp_default_score"]) != "42" || string(imported.Values["imp_default_score"]) != string(manual.Values["imp_default_score"]) {
		t.Fatalf("default value mismatch: imported=%s manual=%s", imported.Values["imp_default_score"], manual.Values["imp_default_score"])
	}
	if string(imported.Values["imp_required_tag"]) != string(manual.Values["imp_required_tag"]) ||
		string(imported.Values["imp_desc"]) != string(manual.Values["imp_desc"]) {
		t.Fatalf("field values mismatch: imported=%v manual=%v", imported.Values, manual.Values)
	}
	if len(imported.AssigneeIDs) != 1 || imported.AssigneeIDs[0] != editor.MemberID {
		t.Fatalf("assignee mismatch: %v", imported.AssigneeIDs)
	}
	if imported.Schedule == nil || imported.Schedule.StartDate != manual.Schedule.StartDate || imported.Schedule.DueDate != manual.Schedule.DueDate {
		t.Fatalf("schedule mismatch: imported=%+v manual=%+v", imported.Schedule, manual.Schedule)
	}

	// Verify work_item.created event in event_outbox matches manual CreateWorkItem.
	loadCreatedOutbox := func(recID string) (bool, map[string]any) {
		var visible bool
		var payload []byte
		must(t, db.QueryRowContext(ctx, `SELECT customer_visible, payload FROM event_outbox
			WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'work_item.created'
				AND payload #>> '{resource,id}' = $3`,
			admin.TenantID, project.ID, recID).Scan(&visible, &payload))
		var env map[string]any
		must(t, json.Unmarshal(payload, &env))
		return visible, env
	}
	manualVis, manualEvt := loadCreatedOutbox(manual.ID)
	importVis, importEvt := loadCreatedOutbox(imported.ID)
	if manualVis != importVis || !importVis {
		t.Fatalf("customer_visible mismatch: manual=%v imported=%v", manualVis, importVis)
	}
	if manualEvt["type"] != importEvt["type"] {
		t.Fatalf("event type mismatch: %v vs %v", manualEvt["type"], importEvt["type"])
	}

	// Verify search_documents fragments match manual CreateWorkItem identically.
	loadSearchFragments := func(recID string) map[string][3]string {
		rows, err := db.QueryContext(ctx, `SELECT fragment_kind || ':' || fragment_id, content, pinyin, initials
			FROM search_documents
			WHERE tenant_id = $1 AND project_id = $2 AND object_kind = 'work_item' AND object_id = $3`,
			admin.TenantID, project.ID, recID)
		must(t, err)
		defer rows.Close()
		out := make(map[string][3]string)
		for rows.Next() {
			var k, c, p, in string
			must(t, rows.Scan(&k, &c, &p, &in))
			out[k] = [3]string{c, p, in}
		}
		must(t, rows.Err())
		return out
	}
	manualDocs := loadSearchFragments(manual.ID)
	importDocs := loadSearchFragments(imported.ID)
	if len(manualDocs) < 2 || len(manualDocs) != len(importDocs) {
		t.Fatalf("search_documents count mismatch: manual=%v imported=%v", manualDocs, importDocs)
	}
	for k, want := range manualDocs {
		if got := importDocs[k]; got != want {
			t.Fatalf("search fragment %s mismatch: got=%v want=%v", k, got, want)
		}
	}
}

func TestRecordImportExecutionParentOrderResumeAndRowFailureOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入层级与断点续跑空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "bug_hierarchy", Name: "子缺陷", ReverseName: "父缺陷", SourceTypeID: "bug", TargetTypeID: "bug", Hierarchy: true},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "导入续跑项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	// Existing parent record that we will archive AFTER preview to trigger a runtime row failure!
	archivedAfterPreview, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug",
		Title:  "预览后将被归档的父项",
	}, "existing-parent-1")
	must(t, err)

	// File layout (HeaderRows=2, data starts at row #3):
	// row #3: child of #4 (forward reference!)
	// row #4: root parent
	// row #5: child of #3 (2nd level)
	// row #6: child of archivedAfterPreview -> will fail at execution time!
	// row #7: child of #6 -> parent failed at execution time -> must be SKIPPED!
	csvBody := strings.Join([]string{
		"__title,__parent",
		"标题,父工作项",
		"子项-引用后行,#4",
		"根父项,",
		"孙项-引用子项,#3",
		"运行时失败父行," + archivedAfterPreview.ID,
		"级联跳过子行,#6",
	}, "\n") + "\n"

	session, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "hierarchy.csv",
		Content:  strings.NewReader(csvBody),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 5 || preview.ErrorRows != 0 {
		t.Fatalf("expected all 5 rows creatable at preview, got %+v", preview)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    preview.PreviewHash,
		IdempotencyKey: "apply-hierarchy-1",
	})
	must(t, err)

	// Archive the referenced parent AFTER apply, BEFORE worker executes!
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archivedAfterPreview.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archivedAfterPreview.ID), true)
	must(t, err)

	drainRecordImports(t, ctx, importer, 10)

	done, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if done.Status != importexport.RecordImportStatusPartiallySucceeded || done.CreatedRows != 3 || done.FailedRows != 1 || done.SkippedRows != 1 {
		t.Fatalf("unexpected hierarchy result: %+v", done)
	}

	// Verify parent-child links were created accurately in DB.
	var id3, id4, id5, status6, status7, errCode7 string
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id = $1::uuid AND row_number = 3`, session.ID).Scan(&id3))
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id = $1::uuid AND row_number = 4`, session.ID).Scan(&id4))
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id = $1::uuid AND row_number = 5`, session.ID).Scan(&id5))
	must(t, db.QueryRowContext(ctx, `SELECT execution_status FROM record_import_rows WHERE import_id = $1::uuid AND row_number = 6`, session.ID).Scan(&status6))
	must(t, db.QueryRowContext(ctx, `SELECT execution_status, COALESCE(error_code,'') FROM record_import_rows WHERE import_id = $1::uuid AND row_number = 7`, session.ID).Scan(&status7, &errCode7))

	if status6 != "failed" || status7 != "skipped" || errCode7 != "parent_row_failed" {
		t.Fatalf("unexpected row 6/7 outcomes: row6=%s row7=%s/%s", status6, status7, errCode7)
	}
	rec3, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, id3)
	must(t, err)
	if rec3.Parent == nil || rec3.Parent.ID != id4 {
		t.Fatalf("expected row #3 parent=%s, got %+v", id4, rec3.Parent)
	}
	rec5, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, id5)
	must(t, err)
	if rec5.Parent == nil || rec5.Parent.ID != id3 {
		t.Fatalf("expected row #5 parent=%s, got %+v", id3, rec5.Parent)
	}

	// All-rows-fail -> session status must be "failed".
	allFailCSV := "__title,__parent\n标题,父工作项\n单独失败行," + archivedAfterPreview.ID + "\n"
	// Restore temporarily for preview, then archive again before execution.
	restored, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archivedAfterPreview.ID,
		lifecycleFixtureRevision(t, repo, admin, project.ID, archivedAfterPreview.ID), false)
	must(t, err)
	failSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "all-fail.csv",
		Content:  strings.NewReader(allFailCSV),
	})
	must(t, err)
	failPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, failSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, failSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    failPrev.PreviewHash,
		IdempotencyKey: "apply-all-fail-1",
	})
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, restored.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, restored.ID), true)
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)
	failDone, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, failSess.ID)
	must(t, err)
	if failDone.Status != importexport.RecordImportStatusFailed || failDone.CreatedRows != 0 || failDone.FailedRows != 1 {
		t.Fatalf("expected failed status when all rows fail, got %+v", failDone)
	}

	// Resumable batching test: 105 rows -> batch 1 respects the 100-row / 200ms dual cap (status=running),
	// subsequent batches finish all 105 rows (status=succeeded) with zero duplicates.
	var sb strings.Builder
	sb.WriteString("__title\n名称\n")
	for i := 1; i <= 105; i++ {
		sb.WriteString("续跑工作项-")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteByte('\n')
	}
	batchSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "batch105.csv",
		Content:  strings.NewReader(sb.String()),
	})
	must(t, err)
	batchPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, batchSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, batchSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    batchPrev.PreviewHash,
		IdempotencyKey: "apply-batch-105",
	})
	must(t, err)

	worked1, err := importer.RunNextRecordImport(ctx)
	must(t, err)
	if !worked1 {
		t.Fatal("expected first batch to run")
	}
	mid, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, batchSess.ID)
	must(t, err)
	if mid.Status != importexport.RecordImportStatusRunning || mid.CreatedRows < 1 || mid.CreatedRows > 100 || mid.FailedRows != 0 || mid.SkippedRows != 0 {
		t.Fatalf("expected 1..100 created and running after batch 1, got %+v", mid)
	}

	remainingSteps := drainRecordImports(t, ctx, importer, 200)
	if remainingSteps < 1 {
		t.Fatal("expected at least one remaining batch to complete 105 rows")
	}
	finished, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, batchSess.ID)
	must(t, err)
	if finished.Status != importexport.RecordImportStatusSucceeded || finished.CreatedRows != 105 {
		t.Fatalf("expected 105 created and succeeded after draining remaining batches, got %+v", finished)
	}
	workedAfter, err := importer.RunNextRecordImport(ctx)
	must(t, err)
	if workedAfter {
		t.Fatal("expected no remaining work after completion")
	}
	var distinctCreated int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT created_record_id) FROM record_import_rows
		WHERE import_id = $1::uuid AND execution_status = 'created'`, batchSess.ID).Scan(&distinctCreated))
	if distinctCreated != 105 {
		t.Fatalf("expected 105 distinct created records without duplicates, got %d", distinctCreated)
	}
}

func TestRecordImportExecutionStalePreviewCancelIdempotencyAndConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入并发与取消空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)

	projects := make([]definitionmodel.Project, 4)
	for i := range 4 {
		p, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name:       "并发导入项目-" + strconv.Itoa(i+1),
			SpaceID:    space.ID,
			TemplateID: release.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		projects[i] = p
	}

	// 1. Stale preview (409) when mapping changes OR project config is republished.
	s1, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "stale.csv",
		Content:  strings.NewReader("__title\n标题\n测试行\n"),
	})
	must(t, err)
	p1, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID)
	must(t, err)
	// Update mapping -> preview becomes stale -> 409.
	_, err = importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID, importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 0, Target: "__title"}},
	})
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    p1.PreviewHash,
		IdempotencyKey: "stale-mapping-key",
	})
	assertImportErrorCode(t, err, http.StatusConflict, "import_preview_required")

	// Re-preview, then republish project config -> 409 stale_import_preview.
	p1, err = importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID)
	must(t, err)
	curDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), projects[0].ID)
	must(t, err)
	curDraft.Configuration.Fields = append(curDraft.Configuration.Fields, configmodel.ProjectField{ID: "extra_f", Key: "extra_f", Name: "新增字段", Kind: "text"})
	savedDraft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), projects[0].ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision:            curDraft.Revision,
		BaseProjectRevision: curDraft.BaseProjectRevision,
		Configuration:       curDraft.Configuration,
	})
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), projects[0].ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision:            savedDraft.Revision,
		BaseProjectRevision: savedDraft.BaseProjectRevision,
	})
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    p1.PreviewHash,
		IdempotencyKey: "stale-config-key",
	})
	assertImportErrorCode(t, err, http.StatusConflict, "stale_import_preview")

	// 2. Re-preview, apply with idempotency replay & conflict, plus cancel mid-run.
	var sb strings.Builder
	sb.WriteString("__title\n名称\n")
	for i := 1; i <= 105; i++ {
		sb.WriteString("取消测试-" + strconv.Itoa(i) + "\n")
	}
	cancelSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "cancel105.csv",
		Content:  strings.NewReader(sb.String()),
	})
	must(t, err)
	cancelPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, cancelSess.ID)
	must(t, err)

	applied1, err := importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, cancelSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    cancelPrev.PreviewHash,
		IdempotencyKey: "cancel-apply-key",
	})
	must(t, err)
	// Same key + same hash -> idempotent replay.
	appliedReplay, err := importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, cancelSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    cancelPrev.PreviewHash,
		IdempotencyKey: "cancel-apply-key",
	})
	must(t, err)
	if appliedReplay.ID != applied1.ID {
		t.Fatalf("idempotent replay mismatch: %+v vs %+v", appliedReplay, applied1)
	}
	// Same key + different hash -> 409 idempotency_conflict.
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, cancelSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    strings.Repeat("a", 64),
		IdempotencyKey: "cancel-apply-key",
	})
	assertImportErrorCode(t, err, http.StatusConflict, "idempotency_conflict")

	// Per-project concurrency limit (max 1): second import in projects[0] rejected with 409.
	p1Re, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, s1.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    p1Re.PreviewHash,
		IdempotencyKey: "project-limit-key",
	})
	assertImportErrorCode(t, err, http.StatusConflict, "record_import_concurrency_limit")

	// Run 1 batch (bounded by 100-row / 200ms dual cap), then cancel -> created rows preserved, remainder skipped.
	worked, err := importer.RunNextRecordImport(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected batch 1 to execute")
	}
	midCancel, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, cancelSess.ID)
	must(t, err)
	if midCancel.Status != importexport.RecordImportStatusRunning || midCancel.CreatedRows < 1 || midCancel.CreatedRows > 100 {
		t.Fatalf("expected 1..100 created and running before cancel, got %+v", midCancel)
	}
	canceled, err := importer.CancelRecordImport(ctx, importExportActorForTest(t, admin), projects[0].ID, cancelSess.ID)
	must(t, err)
	if canceled.Status != importexport.RecordImportStatusCanceled ||
		canceled.CreatedRows != midCancel.CreatedRows ||
		canceled.SkippedRows != 105-midCancel.CreatedRows ||
		canceled.CanceledAt == nil {
		t.Fatalf("unexpected canceled session: %+v (before cancel created=%d)", canceled, midCancel.CreatedRows)
	}
	// Further worker ticks must not process canceled session.
	workedAfterCancel, err := importer.RunNextRecordImport(ctx)
	must(t, err)
	if workedAfterCancel {
		t.Fatal("expected canceled import not to run further")
	}

	// 3. Per-tenant concurrency limit (max 3): enqueue 1 import in projects[0..2], 4th in projects[3] rejected with 409.
	queuedIDs := make([]string, 3)
	for i := range 3 {
		sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), projects[i].ID, importexportbiz.CreateRecordImportInput{
			TypeID:   "bug",
			FileName: "t.csv",
			Content:  strings.NewReader("__title\n标题\n租户并发行\n"),
		})
		must(t, err)
		prev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), projects[i].ID, sess.ID)
		must(t, err)
		_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[i].ID, sess.ID, importexportbiz.ApplyRecordImportInput{
			PreviewHash:    prev.PreviewHash,
			IdempotencyKey: "tenant-limit-" + strconv.Itoa(i),
		})
		must(t, err)
		queuedIDs[i] = sess.ID
	}
	sess4, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), projects[3].ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "t4.csv",
		Content:  strings.NewReader("__title\n标题\n第四项目行\n"),
	})
	must(t, err)
	prev4, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), projects[3].ID, sess4.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[3].ID, sess4.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev4.PreviewHash,
		IdempotencyKey: "tenant-limit-3",
	})
	assertImportErrorCode(t, err, http.StatusConflict, "record_import_concurrency_limit")

	// Drain one queued import -> now project 4 can apply!
	workedOne, err := importer.RunNextRecordImport(ctx)
	must(t, err)
	if !workedOne {
		t.Fatal("expected one tenant import to run")
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), projects[3].ID, sess4.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev4.PreviewHash,
		IdempotencyKey: "tenant-limit-3-retry",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)
	_ = queuedIDs
}

func TestRecordImportErrorReportReimportRoundTripAndAppExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "错误报告重导与应用执行空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "imp_sev", Key: "imp_sev", Name: "严重程度", Kind: "select",
			Options: []configmodel.Option{{ID: "high", Label: "高"}, {ID: "low", Label: "低"}}},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "imp_sev", Required: true},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "错误报告重导项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	csvBody := "__title,imp_sev\n标题,严重程度\n成功行,高\n错误行,不存在的选项\n"
	session, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "partial.csv",
		Content:  strings.NewReader(csvBody),
	})
	must(t, err)
	prev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev.PreviewHash,
		IdempotencyKey: "apply-err-report-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)

	// 1. Fix the bad cell while keeping the versioned error column, then re-import.
	csvReport, err := importer.RecordImportErrors(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.RecordImportFormatCSV)
	must(t, err)
	csvRows, err := csv.NewReader(bytes.NewReader(csvReport.Content)).ReadAll()
	must(t, err)
	if len(csvRows) != 3 || csvRows[0][2] != "__ones_import_error_report_v1:__import_error" || csvRows[2][0] != "错误行" || csvRows[2][2] == "" {
		t.Fatalf("unexpected CSV error report: %#v", csvRows)
	}
	csvRows[2][1] = "低"
	var fixedCSV bytes.Buffer
	w := csv.NewWriter(&fixedCSV)
	must(t, w.WriteAll(csvRows))

	reCSV, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: csvReport.Filename,
		Content:  bytes.NewReader(fixedCSV.Bytes()),
	})
	must(t, err)
	reCSVPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, reCSV.ID)
	must(t, err)
	if reCSVPrev.CreatableRows != 1 || reCSVPrev.ErrorRows != 0 || len(reCSVPrev.ColumnErrors) != 0 {
		t.Fatalf("expected fixed CSV error report to preview cleanly, got %+v", reCSVPrev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, reCSV.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    reCSVPrev.PreviewHash,
		IdempotencyKey: "reimport-csv-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)
	reCSVDone, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, reCSV.ID)
	must(t, err)
	if reCSVDone.Status != importexport.RecordImportStatusSucceeded || reCSVDone.CreatedRows != 1 {
		t.Fatalf("expected fixed CSV re-import to succeed, got %+v", reCSVDone)
	}

	// 2. Download XLSX error report, fix the bad cell, re-import directly!
	xlsxReport, err := importer.RecordImportErrors(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.RecordImportFormatXLSX)
	must(t, err)
	f, err := excelize.OpenReader(bytes.NewReader(xlsxReport.Content))
	must(t, err)
	sheet := f.GetSheetName(0)
	must(t, f.SetCellValue(sheet, "B3", "高"))
	var fixedXLSX bytes.Buffer
	must(t, f.Write(&fixedXLSX))
	_ = f.Close()

	reXLSX, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: xlsxReport.Filename,
		Content:  bytes.NewReader(fixedXLSX.Bytes()),
	})
	must(t, err)
	reXLSXPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, reXLSX.ID)
	must(t, err)
	if reXLSXPrev.CreatableRows != 1 || reXLSXPrev.ErrorRows != 0 || len(reXLSXPrev.ColumnErrors) != 0 {
		t.Fatalf("expected fixed XLSX error report to preview cleanly, got %+v", reXLSXPrev)
	}

	// 3. Application-initiated import executes cleanly in background and respects installation revocation.
	app, err := repo.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{
		Name:   "导入执行应用",
		Scopes: []string{"work_items:write", "work_items:read"},
	})
	must(t, err)
	cred, err := repo.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: app.ID,
		Scopes:        []string{"work_items:write", "work_items:read"},
	})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, cred.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	tok, err := repo.OpenPlatform.IssueApplicationToken(ctx, cred.Installation.TenantID, cred.ClientID, cred.ClientSecret, []string{"work_items:write", "work_items:read"})
	must(t, err)
	appActor, err := resolveInstallation(ctx, repo, tok.AccessToken)
	must(t, err)

	appSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "app.csv",
		Content:  strings.NewReader("__title,imp_sev\n标题,严重程度\n应用导入行,高\n"),
	})
	must(t, err)
	appPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    appPrev.PreviewHash,
		IdempotencyKey: "app-import-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)
	appDone, err := importer.RecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess.ID)
	must(t, err)
	if appDone.Status != importexport.RecordImportStatusSucceeded || appDone.CreatedRows != 1 {
		t.Fatalf("expected app background import to succeed, got %+v", appDone)
	}

	// Revoke installation before execution -> worker fails session cleanly without creating rows.
	appSess2, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "app-revoked.csv",
		Content:  strings.NewReader("__title,imp_sev\n标题,严重程度\n撤权后不应创建,高\n"),
	})
	must(t, err)
	appPrev2, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess2.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess2.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    appPrev2.PreviewHash,
		IdempotencyKey: "app-import-revoked",
	})
	must(t, err)
	must(t, repo.OpenPlatform.UninstallApplication(ctx, testSubject(admin), admin.RequestID, cred.Installation.ID))
	drainRecordImports(t, ctx, importer, 5)
	appDone2, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, appSess2.ID)
	must(t, err)
	if appDone2.Status != importexport.RecordImportStatusFailed || appDone2.CreatedRows != 0 {
		t.Fatalf("expected revoked app import to fail with 0 created, got %+v", appDone2)
	}
}

// TestRecordImportExecutionTimeBudgetResumesOneRowPerBatchOnPostgres verifies
// the batch lock-hold time budget deterministically without relying on real
// wall-clock durations or sleep: injecting a zero time budget must process
// exactly one row per batch while preserving forward #rowNumber parent-before-
// child ordering, failure/skip handling, exact intermediate counts, and zero
// duplicate creations.
func TestRecordImportExecutionTimeBudgetResumesOneRowPerBatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入时间预算空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Relations = append(draft.Relations, configmodel.Relation{
		ID:           "bug_hierarchy_budget",
		Name:         "子缺陷",
		ReverseName:  "父缺陷",
		SourceTypeID: "bug",
		TargetTypeID: "bug",
		Hierarchy:    true,
	})
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:       "导入时间预算项目",
		SpaceID:    space.ID,
		TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)

	// 5 data rows:
	//   row 3: child referencing forward parent #5
	//   row 4: grandchild referencing #3
	//   row 5: root parent (must be created first)
	//   row 6: invalid row (missing title with non-empty priority -> failed)
	//   row 7: independent valid row
	csvBody := strings.Join([]string{
		"__title,__parent,priority",
		"名称,父工作项,优先级",
		"一级子项,#5,normal",
		"二级孙项,#3,normal",
		"顶层父项,,urgent",
		",,urgent",
		"独立工作项,,normal",
	}, "\n") + "\n"

	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "budget-zero.csv",
		Content:  strings.NewReader(csvBody),
	})
	must(t, err)
	var prev importexportbiz.RecordImportPreviewResult
	statements, err := trace.Capture(func() error {
		var err error
		prev, err = importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
		return err
	})
	must(t, err)
	if prev.TotalRows != 5 || prev.CreatableRows != 4 || prev.ErrorRows != 1 {
		t.Fatalf("unexpected preview counts: %+v", prev)
	}
	definitionReads := 0
	for _, statement := range statements {
		if strings.HasPrefix(statement.SQL, "SELECT definition FROM project_config_revisions") {
			definitionReads++
		}
	}
	if definitionReads != 1 {
		t.Fatalf("preview loaded the published definition %d times, want 1", definitionReads)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev.PreviewHash,
		IdempotencyKey: "apply-budget-zero",
	})
	must(t, err)

	// With timeBudget = 0 and batchSize = 100, each call must process EXACTLY 1 row.
	for step := 1; step <= 5; step++ {
		worked, err := importer.RunNextRecordImportWithLimits(ctx, 100, 0)
		must(t, err)
		if !worked {
			t.Fatalf("step %d: expected worker to process 1 row", step)
		}
		cur, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
		must(t, err)
		processed := cur.CreatedRows + cur.FailedRows + cur.SkippedRows
		if processed != step {
			t.Fatalf("step %d: expected exactly %d processed row(s), got %d (created=%d failed=%d skipped=%d status=%s)",
				step, step, processed, cur.CreatedRows, cur.FailedRows, cur.SkippedRows, cur.Status)
		}
		if step < 5 {
			if cur.Status != importexport.RecordImportStatusRunning || cur.FinishedAt != nil {
				t.Fatalf("step %d: expected running before final row, got status=%s finishedAt=%v", step, cur.Status, cur.FinishedAt)
			}
		} else {
			if cur.Status != importexport.RecordImportStatusPartiallySucceeded ||
				cur.CreatedRows != 4 || cur.FailedRows != 1 || cur.SkippedRows != 0 || cur.FinishedAt == nil {
				t.Fatalf("step %d: unexpected final session: %+v", step, cur)
			}
		}
	}

	// No more work remains.
	workedAfter, err := importer.RunNextRecordImportWithLimits(ctx, 100, 0)
	must(t, err)
	if workedAfter {
		t.Fatal("expected no remaining work after 5 one-row batches")
	}

	// Verify parent-before-child ordering and zero duplicate created records.
	var distinctCreated int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT created_record_id) FROM record_import_rows
		WHERE import_id = $1::uuid AND execution_status = 'created'`, sess.ID).Scan(&distinctCreated))
	if distinctCreated != 4 {
		t.Fatalf("expected 4 distinct created records, got %d", distinctCreated)
	}
	var rootID, childID, grandID string
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id=$1::uuid AND row_number=5`, sess.ID).Scan(&rootID))
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id=$1::uuid AND row_number=3`, sess.ID).Scan(&childID))
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id=$1::uuid AND row_number=4`, sess.ID).Scan(&grandID))
	var linkCount int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM record_links
		WHERE tenant_id=$1 AND project_id=$2 AND relation_id='bug_hierarchy_budget'
			AND ((source_id=$3::uuid AND target_id=$4::uuid) OR (source_id=$4::uuid AND target_id=$5::uuid))`,
		admin.TenantID, project.ID, rootID, childID, grandID).Scan(&linkCount))
	if linkCount != 2 {
		t.Fatalf("expected 2 hierarchy links (root->child->grandchild), got %d", linkCount)
	}
}

func TestRecordImportXLSXPercentageExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "百分比导入空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "completion_pct", Key: "completion_pct", Name: "完成进度", Kind: "percentage"})
	for i := range draft.Types {
		if draft.Types[i].ID == "bug" {
			draft.Types[i].FieldBindings = append(draft.Types[i].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "completion_pct"})
		}
	}
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:       "百分比导入项目",
		SpaceID:    space.ID,
		TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)

	wb := excelize.NewFile()
	defer func() { _ = wb.Close() }()
	must(t, wb.SetSheetRow("Sheet1", "A1", &[]any{"__title", "completion_pct"}))
	must(t, wb.SetSheetRow("Sheet1", "A2", &[]any{"名称", "完成进度"}))
	pctStyle, err := wb.NewStyle(&excelize.Style{NumFmt: 9})
	must(t, err)
	must(t, wb.SetCellValue("Sheet1", "A3", "Excel百分比项"))
	must(t, wb.SetCellValue("Sheet1", "B3", 0.5))
	must(t, wb.SetCellStyle("Sheet1", "B3", "B3", pctStyle))
	var xlsxBuf bytes.Buffer
	must(t, wb.Write(&xlsxBuf))

	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "percent.xlsx",
		Content:  bytes.NewReader(xlsxBuf.Bytes()),
	})
	must(t, err)
	prev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	if prev.CreatableRows != 1 || prev.ErrorRows != 0 {
		t.Fatalf("expected clean percentage preview, got %+v", prev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev.PreviewHash,
		IdempotencyKey: "pct-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)

	var createdID string
	must(t, db.QueryRowContext(ctx, `SELECT created_record_id::text FROM record_import_rows WHERE import_id=$1::uuid AND row_number=3`, sess.ID).Scan(&createdID))
	rec, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, createdID)
	must(t, err)
	if got := strings.TrimSpace(string(rec.Values["completion_pct"])); got != "50" {
		t.Fatalf("expected Excel 50%% cell (0.5 + NumFmt 9) to be stored as 50, got %q", got)
	}
}

func TestRecordImportUpdateExportRoundTripAndByCodeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "更新导入往返空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "score", Key: "score", Name: "评分", Kind: "number"},
		configmodel.ProjectField{ID: "window", Key: "window", Name: "窗口期", Kind: "date_range"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "score"},
		configmodel.ProjectFieldBinding{FieldID: "window"},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:             "更新导入往返项目",
		SpaceID:          space.ID,
		TemplateID:       release.ID,
		TemplateRevision: release.Revision,
	})
	must(t, err)
	cfg, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, configmodel.ProjectContentInput{
		Revision:            cfg.Revision,
		Modules:             cfg.Modules,
		TaskTemplates:       cfg.TaskTemplates,
		AutomationTemplates: cfg.AutomationTemplates,
		RecordNumberSeries: []configmodel.RecordNumberSeries{
			{ID: "defects", Prefix: "BUG", TypeIDs: []string{"bug"}},
			{ID: "requirements", Prefix: "REQ", TypeIDs: []string{"requirement"}},
		},
	})
	must(t, err)

	est := 120
	bug1, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:   "bug",
		Title:    "原始缺陷一",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-04-01", DueDate: "2026-04-10", EstimateMinutes: &est},
		Values: map[string]json.RawMessage{
			"priority": json.RawMessage(`"urgent"`),
			"evidence": json.RawMessage(`"初始验证"`),
			"score":    json.RawMessage(`10`),
			"window":   json.RawMessage(`{"startDate":"2026-04-02","endDate":"2026-04-08"}`),
		},
	}, "")
	must(t, err)
	bug2, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:   "bug",
		Title:    "保持不变缺陷二",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-05-01", DueDate: "2026-05-05"},
		Values: map[string]json.RawMessage{
			"priority": json.RawMessage(`"normal"`),
			"evidence": json.RawMessage(`"不改"`),
			"score":    json.RawMessage(`20`),
			"window":   json.RawMessage(`{"startDate":"2026-05-02","endDate":"2026-05-04"}`),
		},
	}, "")
	must(t, err)
	if bug1.DisplayCode != "BUG-1" || bug2.DisplayCode != "BUG-2" {
		t.Fatalf("unexpected display codes: bug1=%q bug2=%q", bug1.DisplayCode, bug2.DisplayCode)
	}

	// 1. Export importable CSV with __id and __code, edit only bug1's evidence, clear bug1's priority cell,
	// leave one part empty in bug1's schedule and window, and keep bug2 semantically unchanged (20.0 == 20).
	exportCols := []string{"__id", "__code", "__title", "__assignees", "__schedule", "priority", "evidence", "score", "window"}
	exported, err := repo.WorkItemQuery.ExportRecords(ctx, workItemQueryCaller(admin), project.ID, workitemqueryfixture.RecordExportInput{
		RecordIDs:  []string{bug1.ID, bug2.ID},
		Columns:    exportCols,
		Format:     importexportbiz.RecordImportFormatCSV,
		Importable: true,
	})
	must(t, err)
	rows, err := csv.NewReader(bytes.NewReader(exported.Content)).ReadAll()
	must(t, err)
	if len(rows) != 4 || !slices.Equal(rows[0], exportCols) || rows[1][0] != "工作项 ID" || rows[1][1] != "展示编号" {
		t.Fatalf("unexpected importable export rows: %#v", rows)
	}
	for i := 2; i < len(rows); i++ {
		switch rows[i][0] {
		case bug1.ID:
			if rows[i][1] != "BUG-1" {
				t.Fatalf("bug1 exported code = %q, want BUG-1", rows[i][1])
			}
			rows[i][4] = "2026-04-01 ~" // Empty due part must preserve 2026-04-10 and estimateMinutes.
			rows[i][5] = ""             // Empty cell must keep existing priority ("urgent").
			rows[i][6] = "导出后更新"        // Only evidence changes on bug1.
			rows[i][8] = "2026-04-02 ~" // Empty end part must preserve 2026-04-08.
		case bug2.ID:
			rows[i][7] = "20.0" // Equivalent decimal must still be unchanged.
		}
	}
	var editedBuf bytes.Buffer
	must(t, csv.NewWriter(&editedBuf).WriteAll(rows))

	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "roundtrip-update.csv",
		Content:  bytes.NewReader(editedBuf.Bytes()),
	})
	must(t, err)
	if sess.Mode != importexportbiz.RecordImportModeUpdate ||
		sess.Columns[0].Status != "matched" || sess.Columns[0].Target != importexportbiz.ImportColID ||
		!sess.Columns[1].Ignored || sess.Columns[1].Status != "ignored" {
		t.Fatalf("unexpected update session mapping: %+v", sess)
	}
	prev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	if prev.TotalRows != 2 || prev.CreatableRows != 0 || prev.UpdatableRows != 1 || prev.UnchangedRows != 1 || prev.ErrorRows != 0 || len(prev.PreviewHash) != 64 {
		t.Fatalf("unexpected update preview: %+v", prev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev.PreviewHash,
		IdempotencyKey: "update-roundtrip-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)

	done, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	if done.Mode != importexportbiz.RecordImportModeUpdate || done.Status != importexport.RecordImportStatusSucceeded ||
		done.CreatedRows != 0 || done.UpdatedRows != 1 || done.UnchangedRows != 1 || done.FailedRows != 0 || done.SkippedRows != 0 {
		t.Fatalf("unexpected completed update session: %+v", done)
	}

	gotBug1, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, bug1.ID)
	must(t, err)
	if gotBug1.Revision != 2 || gotBug1.Title != "原始缺陷一" ||
		gotBug1.Schedule == nil || gotBug1.Schedule.StartDate != "2026-04-01" || gotBug1.Schedule.DueDate != "2026-04-10" ||
		gotBug1.Schedule.EstimateMinutes == nil || *gotBug1.Schedule.EstimateMinutes != est ||
		strings.TrimSpace(string(gotBug1.Values["priority"])) != `"urgent"` ||
		strings.TrimSpace(string(gotBug1.Values["evidence"])) != `"导出后更新"` ||
		strings.TrimSpace(string(gotBug1.Values["score"])) != `10` {
		t.Fatalf("unexpected updated bug1: %+v", gotBug1)
	}
	// Verify bug1 history carries work_item.updated with only ["evidence"], origin="import", and importId.
	hist, err := repo.WorkItems.RecordHistory(ctx, workItemActor(admin), project.ID, bug1.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	foundUpdateHistory := false
	for _, entry := range hist.Items {
		if entry.Type != "work_item.updated" {
			continue
		}
		var data struct {
			TitleChanged bool     `json:"titleChanged"`
			FieldIDs     []string `json:"fieldIds"`
			Origin       string   `json:"origin"`
			ImportID     string   `json:"importId"`
		}
		must(t, json.Unmarshal(entry.Data, &data))
		if !data.TitleChanged && slices.Equal(data.FieldIDs, []string{"evidence"}) &&
			data.Origin == "import" && data.ImportID == sess.ID {
			foundUpdateHistory = true
		}
	}
	if !foundUpdateHistory {
		t.Fatalf("expected work_item.updated history with origin=import and importId=%s, got %+v", sess.ID, hist.Items)
	}

	// Verify unchanged bug2 produced no revision bump and no update event.
	gotBug2, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, bug2.ID)
	must(t, err)
	if gotBug2.Revision != 1 {
		t.Fatalf("unchanged bug2 revision = %d, want 1", gotBug2.Revision)
	}
	var bug2UpdateEvents int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_id=$3
			AND event_type IN ('work_item.updated','work_item.schedule_changed','work_item.assignees_changed')`,
		admin.TenantID, project.ID, bug2.ID).Scan(&bug2UpdateEvents))
	if bug2UpdateEvents != 0 {
		t.Fatalf("unchanged bug2 emitted %d update events, want 0", bug2UpdateEvents)
	}

	// Verify work_item.import_completed summary carries update-mode counters.
	var summaryRaw []byte
	must(t, db.QueryRowContext(ctx, `SELECT details FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_type='record_import'
			AND resource_id=$3 AND event_type='work_item.import_completed'`,
		admin.TenantID, project.ID, sess.ID).Scan(&summaryRaw))
	var summary map[string]any
	must(t, json.Unmarshal(summaryRaw, &summary))
	if len(summary) != 10 || summary["mode"] != "update" || summary["updatedRows"] != float64(1) || summary["unchangedRows"] != float64(1) || summary["createdRows"] != float64(0) {
		t.Fatalf("unexpected update import_completed summary: %+v", summary)
	}

	// 2. Update by display code (__code) with surrounding spaces and lowercase prefix.
	byCodeCSV := "__code,__title\n展示编号,名称\n  bug-1  ,按编号更新标题\n"
	codeSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "by-code.csv",
		Content:  strings.NewReader(byCodeCSV),
	})
	must(t, err)
	codePrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, codeSess.ID)
	must(t, err)
	if codePrev.UpdatableRows != 1 || codePrev.UnchangedRows != 0 || codePrev.ErrorRows != 0 {
		t.Fatalf("unexpected by-code preview: %+v", codePrev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, codeSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    codePrev.PreviewHash,
		IdempotencyKey: "update-by-code-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)
	gotBug1, err = repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, bug1.ID)
	must(t, err)
	if gotBug1.Title != "按编号更新标题" || gotBug1.Revision != 3 {
		t.Fatalf("bug1 after by-code update: title=%q rev=%d", gotBug1.Title, gotBug1.Revision)
	}

	// Creation requires explicit consent to ignore identifiers.
	createSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "create-from-export.csv",
		Content:  bytes.NewReader(exported.Content),
	})
	must(t, err)
	if createSess.Mode != importexportbiz.RecordImportModeCreate ||
		createSess.Columns[0].ErrorCode != "read_only_field" || createSess.Columns[1].ErrorCode != "read_only_field" {
		t.Fatalf("create mode must reject read-only identifiers: %+v", createSess)
	}
	createPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, createSess.ID)
	must(t, err)
	if createPrev.PreviewHash != "" || len(createPrev.ColumnErrors) != 2 || createPrev.CreatableRows != 0 {
		t.Fatalf("read-only identifiers allowed creation: %+v", createPrev)
	}
	_, err = importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, admin), project.ID, createSess.ID, importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 0, Ignored: true}, {Index: 1, Ignored: true}},
	})
	must(t, err)
	createPrev, err = importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, createSess.ID)
	must(t, err)
	if createPrev.CreatableRows != 2 || createPrev.UpdatableRows != 0 || createPrev.UnchangedRows != 0 || createPrev.ErrorRows != 0 {
		t.Fatalf("unexpected create preview from exported file: %+v", createPrev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, createSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    createPrev.PreviewHash,
		IdempotencyKey: "create-from-export-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)
	createDone, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, createSess.ID)
	must(t, err)
	if createDone.Status != importexport.RecordImportStatusSucceeded || createDone.CreatedRows != 2 || createDone.UpdatedRows != 0 {
		t.Fatalf("unexpected create result from exported file: %+v", createDone)
	}
	var createSummaryRaw []byte
	must(t, db.QueryRowContext(ctx, `SELECT details FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_type='record_import'
			AND resource_id=$3 AND event_type='work_item.import_completed'`,
		admin.TenantID, project.ID, createSess.ID).Scan(&createSummaryRaw))
	var createSummary map[string]any
	must(t, json.Unmarshal(createSummaryRaw, &createSummary))
	if len(createSummary) != 10 || createSummary["mode"] != "create" || createSummary["createdRows"] != float64(2) ||
		createSummary["updatedRows"] != float64(0) || createSummary["unchangedRows"] != float64(0) {
		t.Fatalf("unexpected create import_completed summary, got %+v", createSummary)
	}

	// 4. Only updates need an identifier column.
	noIDCSV := "__title,priority\n名称,优先级\n无标识列新建项,normal\n"
	noIDCreate, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		FileName: "noID-create.csv",
		Content:  strings.NewReader(noIDCSV),
	})
	must(t, err)
	noIDCreatePrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, noIDCreate.ID)
	must(t, err)
	if noIDCreatePrev.CreatableRows != 1 || noIDCreatePrev.ErrorRows != 0 {
		t.Fatalf("noID create preview failed: %+v", noIDCreatePrev)
	}
	noIDUpdate, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "noID-update.csv",
		Content:  strings.NewReader(noIDCSV),
	})
	must(t, err)
	noIDUpdatePrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, noIDUpdate.ID)
	must(t, err)
	if noIDUpdatePrev.PreviewHash != "" || len(noIDUpdatePrev.ColumnErrors) != 1 ||
		noIDUpdatePrev.ColumnErrors[0].ErrorCode != "missing_identifier_column" {
		t.Fatalf("expected missing_identifier_column for noID update file: %+v", noIDUpdatePrev)
	}
}

func TestRecordImportUpdateValidationErrorsAndPermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	adminGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "更新导入管理组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "更新导入校验空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "write_locked", Key: "write_locked", Name: "受限写字段", Kind: "text"},
		configmodel.ProjectField{ID: "qa_note", Key: "qa_note", Name: "质量备注", Kind: "text"},
		configmodel.ProjectField{ID: "hidden_writable", Key: "hidden_writable", Name: "不可读可写字段", Kind: "text"},
	)
	draft.Types[0].Visibility = "participants"
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "write_locked", WriteGroupIDs: []string{adminGroup.ID}},
		configmodel.ProjectFieldBinding{FieldID: "qa_note", WriteRoleIDs: []string{"qa"}},
		configmodel.ProjectFieldBinding{FieldID: "hidden_writable", ReadGroupIDs: []string{adminGroup.ID}},
	)
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{
		ID: "secret_type", Key: "secret_type", Name: "机密类型", ReadGroupIDs: []string{adminGroup.ID},
	})
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:             "更新导入校验项目",
		SpaceID:          space.ID,
		TemplateID:       release.ID,
		TemplateRevision: release.Revision,
	})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	activeBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "正常可见缺陷", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	unreadableBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "不可读缺陷", AssigneeIDs: []string{admin.MemberID},
	}, "")
	must(t, err)
	archivedBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "已归档缺陷", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archivedBug.ID,
		lifecycleFixtureRevision(t, repo, admin, project.ID, archivedBug.ID), true)
	must(t, err)
	frozenBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "已冻结缺陷", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	_, err = repo.WorkItems.FreezeRecord(ctx, workItemActor(admin), project.ID, frozenBug.ID, workitemmodel.FreezeRecordInput{
		Revision: lifecycleFixtureRevision(t, repo, admin, project.ID, frozenBug.ID),
	})
	must(t, err)
	terminatedBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "已终止缺陷", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	_, err = repo.WorkItems.TerminateRecord(ctx, workItemActor(admin), project.ID, terminatedBug.ID, workitemmodel.TerminateRecordInput{
		Revision: lifecycleFixtureRevision(t, repo, admin, project.ID, terminatedBug.ID),
	})
	must(t, err)
	reqItem, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "类型不匹配需求", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	hiddenTypeItem, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "secret_type", Title: "隐藏类型工作项", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	qaBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:          "bug",
		Title:           "有角色写权限缺陷",
		AssigneeIDs:     []string{editor.MemberID},
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, "")
	must(t, err)
	nonQaBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:          "bug",
		Title:           "无角色写权限缺陷",
		AssigneeIDs:     []string{editor.MemberID},
		RoleAssignments: map[string][]string{"qa": {admin.MemberID}},
	}, "")
	must(t, err)

	// 1. Unknown, unreadable (including duplicate unreadable rows), hidden type, archived, wrong type, frozen, terminated, and duplicate rows.
	const unknownID = "01950000-0000-7000-8000-000000000999"
	errCSV := strings.Join([]string{
		"__id,__title",
		"工作项 ID,名称",
		unknownID + ",未知工作项",
		unreadableBug.ID + ",无权限工作项一",
		unreadableBug.ID + ",无权限工作项二",
		hiddenTypeItem.ID + ",隐藏类型工作项",
		archivedBug.ID + ",已归档工作项",
		reqItem.ID + ",跨类型工作项",
		frozenBug.ID + ",已冻结工作项",
		terminatedBug.ID + ",已终止工作项",
		activeBug.ID + ",重复行一",
		activeBug.ID + ",重复行二",
	}, "\n") + "\n"
	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, editor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "validation-errors.csv",
		Content:  strings.NewReader(errCSV),
	})
	must(t, err)
	prev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, editor), project.ID, sess.ID)
	must(t, err)
	if prev.TotalRows != 10 || prev.UpdatableRows != 0 || prev.UnchangedRows != 0 || prev.ErrorRows != 10 || prev.PreviewHash != "" {
		t.Fatalf("expected all 10 rows to error, got %+v", prev)
	}
	errByRow := make(map[int]importexportbiz.RecordImportRowError, len(prev.RowErrors))
	for _, re := range prev.RowErrors {
		errByRow[re.RowNumber] = re
	}
	for _, r := range []int{4, 5, 6} {
		if errByRow[r].Code != "record_not_found" || errByRow[r].Message != errByRow[3].Message {
			t.Fatalf("row %d must match unknown item error: unknown=%+v got=%+v", r, errByRow[3], errByRow[r])
		}
	}
	if errByRow[7].Code != "record_not_found" ||
		errByRow[8].Code != "record_type_mismatch" ||
		errByRow[9].Code != "record_frozen" ||
		errByRow[10].Code != "record_terminated" ||
		errByRow[11].Code != "duplicate_import_record" ||
		errByRow[12].Code != "duplicate_import_record" {
		t.Fatalf("unexpected row error codes: %+v", errByRow)
	}

	// 2. Field permissions: unreadable-but-writable field looks unknown; group-locked column blocks at mapping; role-locked column enforces per row.
	permCSV := strings.Join([]string{
		"__id,write_locked,qa_note,hidden_writable",
		"工作项 ID,受限写字段,质量备注,不可读可写字段",
		qaBug.ID + ",无权写入,质量通过,隐藏值",
		nonQaBug.ID + ",无权写入,越权写入,隐藏值",
	}, "\n") + "\n"
	permSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, editor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "field-perms.csv",
		Content:  strings.NewReader(permCSV),
	})
	must(t, err)
	permPrevBlocked, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID)
	must(t, err)
	if permPrevBlocked.PreviewHash != "" || len(permPrevBlocked.ColumnErrors) != 2 ||
		permPrevBlocked.ColumnErrors[0].Target != "write_locked" || permPrevBlocked.ColumnErrors[0].ErrorCode != "field_write_forbidden" ||
		permPrevBlocked.ColumnErrors[1].ErrorCode != "unknown_column" || permPrevBlocked.ColumnErrors[1].Target != "" {
		t.Fatalf("expected field_write_forbidden on write_locked and unknown_column on hidden_writable: %+v", permPrevBlocked)
	}

	// Ignore write_locked and hidden_writable -> qa_note passes for qaBug and fails per row for nonQaBug.
	_, err = importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID, importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{
			{Index: 0, Target: importexportbiz.ImportColID},
			{Index: 1, Ignored: true},
			{Index: 2, Target: "qa_note"},
			{Index: 3, Ignored: true},
		},
	})
	must(t, err)
	permPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID)
	must(t, err)
	if permPrev.UpdatableRows != 1 || permPrev.ErrorRows != 1 || len(permPrev.RowErrors) != 1 ||
		permPrev.RowErrors[0].RowNumber != 4 || permPrev.RowErrors[0].Code != "field_write_forbidden" || permPrev.RowErrors[0].Column != "qa_note" {
		t.Fatalf("expected row-level field_write_forbidden on nonQaBug: %+v", permPrev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    permPrev.PreviewHash,
		IdempotencyKey: "perm-update-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)

	permDone, err := importer.RecordImport(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID)
	must(t, err)
	if permDone.Status != importexport.RecordImportStatusPartiallySucceeded || permDone.UpdatedRows != 1 || permDone.FailedRows != 1 {
		t.Fatalf("unexpected partial update result: %+v", permDone)
	}
	gotQa, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, qaBug.ID)
	must(t, err)
	gotNonQa, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, nonQaBug.ID)
	must(t, err)
	if strings.TrimSpace(string(gotQa.Values["qa_note"])) != `"质量通过"` || gotNonQa.Revision != 1 {
		t.Fatalf("unexpected role-write outcomes: qa=%+v nonQa=%+v", gotQa, gotNonQa)
	}

	// Error report includes only the failed row.
	errReport, err := importer.RecordImportErrors(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID, importexportbiz.RecordImportFormatCSV)
	must(t, err)
	reportRows, err := csv.NewReader(bytes.NewReader(errReport.Content)).ReadAll()
	must(t, err)
	if len(reportRows) != 3 || reportRows[2][0] != nonQaBug.ID || reportRows[2][4] == "" {
		t.Fatalf("unexpected update error report rows: %#v", reportRows)
	}
}

func TestRecordImportUpdateCrashRecoveryCancelAndApplicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "更新导入恢复空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:             "更新导入恢复项目",
		SpaceID:          space.ID,
		TemplateID:       release.ID,
		TemplateRevision: release.Revision,
	})
	must(t, err)

	bugA, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "恢复测试A", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"v0"`)},
	}, "")
	must(t, err)
	bugB, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "恢复测试B", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"v0"`)},
	}, "")
	must(t, err)

	// 1. Repeated attempt / resume after 1-row batch: row 1 must never be written twice.
	resumeCSV := strings.Join([]string{
		"__id,evidence",
		"工作项 ID,验证意见",
		bugA.ID + ",v1-A",
		bugB.ID + ",v1-B",
	}, "\n") + "\n"
	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "resume-update.csv",
		Content:  strings.NewReader(resumeCSV),
	})
	must(t, err)
	prev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	applied1, err := importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev.PreviewHash,
		IdempotencyKey: "resume-update-key",
	})
	must(t, err)
	// Repeated apply with the same idempotency key is idempotent.
	applied2, err := importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    prev.PreviewHash,
		IdempotencyKey: "resume-update-key",
	})
	must(t, err)
	if applied2.ID != applied1.ID || applied2.Status != applied1.Status {
		t.Fatalf("idempotent apply replay mismatch: first=%+v second=%+v", applied1, applied2)
	}

	worked, err := importer.RunNextRecordImportWithLimits(ctx, 1, 0)
	must(t, err)
	if !worked {
		t.Fatal("expected first 1-row batch to process row 1")
	}
	mid, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	if mid.Status != importexport.RecordImportStatusRunning || mid.UpdatedRows != 1 {
		t.Fatalf("unexpected mid-batch state: %+v", mid)
	}
	worked, err = importer.RunNextRecordImportWithLimits(ctx, 1, 0)
	must(t, err)
	if !worked {
		t.Fatal("expected second 1-row batch to process row 2")
	}
	worked, err = importer.RunNextRecordImportWithLimits(ctx, 1, 0)
	must(t, err)
	if worked {
		t.Fatal("expected no remaining work after 2 batches")
	}
	done, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	if done.Status != importexport.RecordImportStatusSucceeded || done.UpdatedRows != 2 {
		t.Fatalf("unexpected final resumed session: %+v", done)
	}
	gotA, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, bugA.ID)
	must(t, err)
	gotB, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, bugB.ID)
	must(t, err)
	if gotA.Revision != 2 || gotB.Revision != 2 {
		t.Fatalf("expected each item to be written exactly once: revA=%d revB=%d", gotA.Revision, gotB.Revision)
	}
	var bugAUpdateEvents int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_id=$3 AND event_type='work_item.updated'`,
		admin.TenantID, project.ID, bugA.ID).Scan(&bugAUpdateEvents))
	if bugAUpdateEvents != 1 {
		t.Fatalf("bugA work_item.updated event count = %d, want 1", bugAUpdateEvents)
	}

	// 2. Cancellation works in update mode.
	cancelSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "cancel-update.csv",
		Content:  strings.NewReader("__id,evidence\n工作项 ID,验证意见\n" + bugA.ID + ",canceled\n"),
	})
	must(t, err)
	canceled, err := importer.CancelRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID)
	must(t, err)
	if canceled.Status != importexport.RecordImportStatusCanceled || canceled.CanceledAt == nil {
		t.Fatalf("expected canceled update session, got %+v", canceled)
	}

	// 3. Application installation update import requires work_items:read alongside work_items:write.
	scopes := []string{"work_items:write", "work_items:read"}
	cred := installLinkTestApplication(t, repo, admin, project, "更新导入应用", "editor", scopes)
	writeOnlyAppActor := issueEventTestPrincipal(t, repo, cred, []string{"work_items:write"})
	_, err = importer.CreateRecordImport(ctx, importExportActorForTest(t, writeOnlyAppActor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "app-write-only.csv",
		Content:  strings.NewReader("__id,evidence\n工作项 ID,验证意见\n" + bugA.ID + ",无读权限\n"),
	})
	assertImportErrorCode(t, err, http.StatusForbidden, "insufficient_scope")

	appActor := issueEventTestPrincipal(t, repo, cred, scopes)

	appSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:   "bug",
		Mode:     importexportbiz.RecordImportModeUpdate,
		FileName: "app-update.csv",
		Content:  strings.NewReader("__id,evidence\n工作项 ID,验证意见\n" + bugA.ID + ",应用更新\n"),
	})
	must(t, err)
	appPrev, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess.ID)
	must(t, err)
	if appPrev.UpdatableRows != 1 || appPrev.ErrorRows != 0 {
		t.Fatalf("unexpected app update preview: %+v", appPrev)
	}
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    appPrev.PreviewHash,
		IdempotencyKey: "app-update-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 5)

	appDone, err := importer.RecordImport(ctx, importExportActorForTest(t, appActor), project.ID, appSess.ID)
	must(t, err)
	if appDone.Status != importexport.RecordImportStatusSucceeded || appDone.UpdatedRows != 1 {
		t.Fatalf("unexpected app update session: %+v", appDone)
	}
	var appAuditCount int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_id=$3 AND event_type='work_item.updated'
			AND actor_installation_id=$4 AND details->>'origin'='import' AND details->>'importId'=$5`,
		admin.TenantID, project.ID, bugA.ID, cred.Installation.ID, appSess.ID).Scan(&appAuditCount))
	if appAuditCount != 1 {
		t.Fatalf("expected 1 application-attributed work_item.updated audit event, got %d", appAuditCount)
	}
}
