package store_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/importexportfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestRecordImportTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	importer := importExportServiceForTest(db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	adminGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "管理员专用组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "导入模板测试空间")
	must(t, err)

	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Fields = append(draft.Fields,
		store.ProjectField{ID: "severity", Key: "severity", Name: "严重程度", Kind: "select",
			Options: []store.Option{{ID: "s1", Label: "致命"}, {ID: "s2", Label: "一般"}}},
		store.ProjectField{ID: "tags_multi", Key: "tags_multi", Name: "影响模块", Kind: "multi_select",
			Options: []store.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "接口"}}},
		store.ProjectField{ID: "score", Key: "score", Name: "评分", Kind: "number"},
		store.ProjectField{ID: "calc_score", Key: "calc_score", Name: "自动总分", Kind: "formula",
			Formula: &store.FormulaDefinition{
				ResultKind: "number",
				Expression: store.FormulaExpression{
					Op: "multiply",
					Args: []store.FormulaExpression{
						{Op: "field", FieldID: "score"},
						{Op: "literal", Kind: "number", Value: json.RawMessage("2")},
					},
				},
			}},
		store.ProjectField{ID: "secret_note", Key: "secret_note", Name: "机密备注", Kind: "text"},
		store.ProjectField{ID: "write_locked", Key: "write_locked", Name: "审核意见", Kind: "text"},
		store.ProjectField{ID: "files", Key: "files", Name: "附件", Kind: "attachment"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "severity"},
		store.ProjectFieldBinding{FieldID: "tags_multi"},
		store.ProjectFieldBinding{FieldID: "score"},
		store.ProjectFieldBinding{FieldID: "calc_score"},
		store.ProjectFieldBinding{FieldID: "secret_note", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
		store.ProjectFieldBinding{FieldID: "write_locked", WriteGroupIDs: []string{adminGroup.ID}},
		store.ProjectFieldBinding{FieldID: "files"},
	)
	draft.Relations = append(draft.Relations,
		store.Relation{ID: "parent_req", Name: "包含缺陷", ReverseName: "所属需求", SourceTypeID: "requirement", TargetTypeID: "bug", Hierarchy: true},
		store.Relation{ID: "relates_req", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
	)
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "导入模板项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	// Admin downloads XLSX template
	tpl, err := importer.RecordImportTemplate(ctx, importExportActorForTest(t, admin), project.ID, "bug", "xlsx")
	must(t, err)
	if tpl.ContentType != importexportfixture.RecordImportContentTypeXLSX || tpl.Filename != "import-template-bug.xlsx" {
		t.Fatalf("unexpected template metadata: %+v", tpl)
	}
	colIDs := make([]string, 0, len(tpl.Columns))
	for _, col := range tpl.Columns {
		colIDs = append(colIDs, col.ID)
	}
	for _, want := range []string{"__title", "__parent", "__assignees", "__schedule", "severity", "tags_multi", "score", "secret_note", "write_locked", "__relation.relates_req"} {
		if !slices.Contains(colIDs, want) {
			t.Fatalf("admin template missing writable column %q: %v", want, colIDs)
		}
	}
	for _, forbid := range []string{"calc_score", "files"} {
		if slices.Contains(colIDs, forbid) {
			t.Fatalf("admin template leaked non-importable column %q: %v", forbid, colIDs)
		}
	}
	xlsxFile, err := excelize.OpenReader(bytes.NewReader(tpl.Content))
	must(t, err)
	defer func() { _ = xlsxFile.Close() }()
	hiddenVisible, err := xlsxFile.GetSheetVisible("_options")
	must(t, err)
	if hiddenVisible {
		t.Fatal("_options sheet must be hidden")
	}
	dvs, err := xlsxFile.GetDataValidations("工作项导入")
	must(t, err)
	if len(dvs) < 2 {
		t.Fatalf("expected dropdown validations for select and multi_select, got %d", len(dvs))
	}

	// Editor without adminGroup: must NOT see secret_note or write_locked
	editorTpl, err := importer.RecordImportTemplate(ctx, importExportActorForTest(t, editor), project.ID, "bug", "csv")
	must(t, err)
	if editorTpl.ContentType != importexportfixture.RecordImportContentTypeCSV {
		t.Fatalf("unexpected CSV content type: %s", editorTpl.ContentType)
	}
	csvRows, err := csv.NewReader(bytes.NewReader(editorTpl.Content)).ReadAll()
	must(t, err)
	if len(csvRows) != 2 {
		t.Fatalf("expected 2 header rows in CSV template, got %d", len(csvRows))
	}
	if slices.Contains(csvRows[0], "secret_note") || slices.Contains(csvRows[0], "write_locked") || slices.Contains(csvRows[0], "calc_score") {
		t.Fatalf("editor template leaked non-writable columns: %v", csvRows[0])
	}

	// Viewer cannot download import template
	_, err = importer.RecordImportTemplate(ctx, importExportActorForTest(t, viewer), project.ID, "bug", "xlsx")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	// Application with work_items:write + editor grant cannot write __assignees
	writeScopes := []string{store.ApplicationScopeWorkItemsWrite}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "导入应用", Visibility: "private", Scopes: writeScopes})
	must(t, err)
	inst, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: writeScopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, inst.Installation.ID, project.ID, "editor")
	must(t, err)
	appActor := issueEventTestPrincipal(t, repo, inst, writeScopes)
	appTpl, err := importer.RecordImportTemplate(ctx, importExportActorForTest(t, appActor), project.ID, "bug", "csv")
	must(t, err)
	for _, col := range appTpl.Columns {
		if col.ID == "__assignees" || col.ID == "secret_note" || col.ID == "write_locked" {
			t.Fatalf("application template included forbidden column %q", col.ID)
		}
	}
}

func TestRecordExportFormatAndImportableAlignmentOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	adminGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "导出机密组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "导出导入对齐")
	must(t, err)

	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Fields = append(draft.Fields,
		store.ProjectField{ID: "severity", Key: "severity", Name: "严重程度", Kind: "select",
			Options: []store.Option{{ID: "s1", Label: "致命"}, {ID: "s2", Label: "一般"}}},
		store.ProjectField{ID: "modules", Key: "modules", Name: "模块", Kind: "multi_select",
			Options: []store.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "前端"}}},
		store.ProjectField{ID: "urgent", Key: "urgent", Name: "紧急", Kind: "boolean"},
		store.ProjectField{ID: "window", Key: "window", Name: "窗口期", Kind: "date_range"},
		store.ProjectField{ID: "secret_col", Key: "secret_col", Name: "机密列", Kind: "text"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "severity"},
		store.ProjectFieldBinding{FieldID: "modules"},
		store.ProjectFieldBinding{FieldID: "urgent"},
		store.ProjectFieldBinding{FieldID: "window"},
		store.ProjectFieldBinding{FieldID: "secret_col", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
	)
	draft.Types[1].Visibility = "participants"
	draft.Relations = append(draft.Relations,
		store.Relation{ID: "parent_req", Name: "包含缺陷", ReverseName: "所属需求", SourceTypeID: "requirement", TargetTypeID: "bug", Hierarchy: true},
		store.Relation{ID: "relates_req", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
	)
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "导出对齐项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	visibleReq, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "可见需求", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	hiddenReq, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "隐藏需求",
	}, "")
	must(t, err)

	bug1, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID:      "bug",
		Title:       "可导入导出测试",
		AssigneeIDs: []string{admin.MemberID, editor.MemberID},
		Schedule:    &store.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-10"},
		Values: map[string]json.RawMessage{
			"severity":   json.RawMessage(`"s1"`),
			"modules":    json.RawMessage(`["m1","m2"]`),
			"urgent":     json.RawMessage(`true`),
			"window":     json.RawMessage(`{"startDate":"2026-12-02","endDate":"2026-12-08"}`),
			"secret_col": json.RawMessage(`"绝密信息"`),
		},
		InitialLinks: []store.CreateRecordInitialLink{
			{RelationID: "parent_req", Direction: "reverse", RecordID: visibleReq.ID},
			{RelationID: "relates_req", Direction: "forward", RecordID: visibleReq.ID},
			{RelationID: "relates_req", Direction: "forward", RecordID: hiddenReq.ID},
		},
	}, "")
	must(t, err)

	columns := []string{"__title", "__parent", "__assignees", "__schedule", "severity", "modules", "urgent", "window", "__relation.relates_req"}

	// 1. Export as importable XLSX (admin)
	xlsxRes, err := exportRecords(repo, ctx, admin, project.ID, recordExportInput{
		RecordIDs:  []string{bug1.ID},
		Columns:    columns,
		Format:     "xlsx",
		Importable: true,
	})
	must(t, err)
	if xlsxRes.ContentType != importexportfixture.RecordImportContentTypeXLSX || xlsxRes.Filename != "work-items.xlsx" || xlsxRes.Count != 1 {
		t.Fatalf("unexpected xlsx export metadata: %+v", xlsxRes)
	}
	var streamed [][]string
	must(t, importexportfixture.StreamRecordImportFile("xlsx", bytes.NewReader(xlsxRes.Content), func(_ int, cells []string) error {
		streamed = append(streamed, cells)
		return nil
	}))
	if len(streamed) != 3 {
		t.Fatalf("expected 2 header rows + 1 data row in importable xlsx, got %#v", streamed)
	}
	if !slices.Equal(streamed[0], columns) {
		t.Fatalf("row 1 should be exact field IDs: got %v, want %v", streamed[0], columns)
	}
	if streamed[1][0] != "名称" || streamed[1][1] != "父工作项" || streamed[1][4] != "严重程度" || streamed[1][8] != "关联需求" {
		t.Fatalf("unexpected row 2 display names: %v", streamed[1])
	}
	if streamed[2][0] != "可导入导出测试" ||
		streamed[2][1] != visibleReq.ID ||
		streamed[2][3] != "2026-12-01 ~ 2026-12-10" ||
		streamed[2][4] != "s1" ||
		streamed[2][5] != "m1|m2" ||
		streamed[2][6] != "true" ||
		streamed[2][7] != "2026-12-02 ~ 2026-12-08" ||
		!strings.Contains(streamed[2][8], visibleReq.ID) || !strings.Contains(streamed[2][8], hiddenReq.ID) {
		t.Fatalf("unexpected importable xlsx data row: %#v", streamed[2])
	}

	// 2. Export as importable CSV by non-admin editor: must NOT expose hiddenReq or secret_col name/value
	editorCols := []string{"__title", "__parent", "secret_col", "__relation.relates_req"}
	csvRes, err := exportRecords(repo, ctx, editor, project.ID, recordExportInput{
		RecordIDs:  []string{bug1.ID},
		Columns:    editorCols,
		Format:     "csv",
		Importable: true,
	})
	must(t, err)
	var csvStreamed [][]string
	must(t, importexportfixture.StreamRecordImportFile("csv", bytes.NewReader(csvRes.Content), func(_ int, cells []string) error {
		csvStreamed = append(csvStreamed, cells)
		return nil
	}))
	if len(csvStreamed) != 3 {
		t.Fatalf("expected 3 rows in importable csv, got %#v", csvStreamed)
	}
	if csvStreamed[1][2] == "机密列" {
		t.Fatalf("importable export leaked unreadable field display name: %v", csvStreamed[1])
	}
	if csvStreamed[2][2] != "" {
		t.Fatalf("importable export leaked unreadable field value: %v", csvStreamed[2])
	}
	if strings.Contains(csvStreamed[2][3], hiddenReq.ID) {
		t.Fatalf("export leaked hidden related record ID: %v", csvStreamed[2][3])
	}
	if csvStreamed[2][3] != visibleReq.ID {
		t.Fatalf("expected only visible related record %s, got %q", visibleReq.ID, csvStreamed[2][3])
	}

	// 3. Export as non-importable XLSX (1 header row)
	plainXlsx, err := exportRecords(repo, ctx, admin, project.ID, recordExportInput{
		RecordIDs: []string{bug1.ID},
		Columns:   []string{"__title", "severity"},
		Format:    "xlsx",
	})
	must(t, err)
	var plainRows [][]string
	must(t, importexportfixture.StreamRecordImportFile("xlsx", bytes.NewReader(plainXlsx.Content), func(_ int, cells []string) error {
		plainRows = append(plainRows, cells)
		return nil
	}))
	if len(plainRows) != 2 || plainRows[0][0] != "名称" || plainRows[0][1] != "严重程度" || plainRows[1][0] != "可导入导出测试" {
		t.Fatalf("unexpected non-importable xlsx rows: %#v", plainRows)
	}
}
