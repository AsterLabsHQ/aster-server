package importexport_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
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

func TestRecordImportTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	adminGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "管理员专用组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入模板测试空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "severity", Key: "severity", Name: "严重程度", Kind: "select",
			Options: []configmodel.Option{{ID: "s1", Label: "致命"}, {ID: "s2", Label: "一般"}}},
		configmodel.ProjectField{ID: "tags_multi", Key: "tags_multi", Name: "影响模块", Kind: "multi_select",
			Options: []configmodel.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "接口"}}},
		configmodel.ProjectField{ID: "score", Key: "score", Name: "评分", Kind: "number"},
		configmodel.ProjectField{ID: "calc_score", Key: "calc_score", Name: "自动总分", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{
				ResultKind: "number",
				Expression: configmodel.FormulaExpression{
					Op: "multiply",
					Args: []configmodel.FormulaExpression{
						{Op: "field", FieldID: "score"},
						{Op: "literal", Kind: "number", Value: json.RawMessage("2")},
					},
				},
			}},
		configmodel.ProjectField{ID: "secret_note", Key: "secret_note", Name: "机密备注", Kind: "text"},
		configmodel.ProjectField{ID: "write_locked", Key: "write_locked", Name: "审核意见", Kind: "text"},
		configmodel.ProjectField{ID: "files", Key: "files", Name: "附件", Kind: "attachment"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "severity"},
		configmodel.ProjectFieldBinding{FieldID: "tags_multi"},
		configmodel.ProjectFieldBinding{FieldID: "score"},
		configmodel.ProjectFieldBinding{FieldID: "calc_score"},
		configmodel.ProjectFieldBinding{FieldID: "secret_note", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
		configmodel.ProjectFieldBinding{FieldID: "write_locked", WriteGroupIDs: []string{adminGroup.ID}},
		configmodel.ProjectFieldBinding{FieldID: "files"},
	)
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "parent_req", Name: "包含缺陷", ReverseName: "所属需求", SourceTypeID: "requirement", TargetTypeID: "bug", Hierarchy: true},
		configmodel.Relation{ID: "relates_req", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "导入模板项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	// Admin downloads XLSX template
	tpl, err := importer.RecordImportTemplate(ctx, importExportActorForTest(t, admin), project.ID, "bug", "xlsx")
	must(t, err)
	if tpl.ContentType != importexportbiz.RecordImportContentTypeXLSX || tpl.Filename != "import-template-bug.xlsx" {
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
	if editorTpl.ContentType != importexportbiz.RecordImportContentTypeCSV {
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
	assertImportErrorCode(t, err, http.StatusForbidden, "project_read_only")

	// Application with work_items:write + editor grant cannot write __assignees
	writeScopes := []string{"work_items:write"}
	app, err := repo.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "导入应用", Visibility: "private", Scopes: writeScopes})
	must(t, err)
	inst, err := repo.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: writeScopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, inst.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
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
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	adminGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "导出机密组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导出导入对齐")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "severity", Key: "severity", Name: "严重程度", Kind: "select",
			Options: []configmodel.Option{{ID: "s1", Label: "致命"}, {ID: "s2", Label: "一般"}}},
		configmodel.ProjectField{ID: "modules", Key: "modules", Name: "模块", Kind: "multi_select",
			Options: []configmodel.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "前端"}}},
		configmodel.ProjectField{ID: "urgent", Key: "urgent", Name: "紧急", Kind: "boolean"},
		configmodel.ProjectField{ID: "window", Key: "window", Name: "窗口期", Kind: "date_range"},
		configmodel.ProjectField{ID: "secret_col", Key: "secret_col", Name: "机密列", Kind: "text"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "severity"},
		configmodel.ProjectFieldBinding{FieldID: "modules"},
		configmodel.ProjectFieldBinding{FieldID: "urgent"},
		configmodel.ProjectFieldBinding{FieldID: "window"},
		configmodel.ProjectFieldBinding{FieldID: "secret_col", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
	)
	draft.Types[1].Visibility = "participants"
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "parent_req", Name: "包含缺陷", ReverseName: "所属需求", SourceTypeID: "requirement", TargetTypeID: "bug", Hierarchy: true},
		configmodel.Relation{ID: "relates_req", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "导出对齐项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	visibleReq, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "可见需求", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	hiddenReq, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "隐藏需求",
	}, "")
	must(t, err)

	bug1, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "bug",
		Title:       "可导入导出测试",
		AssigneeIDs: []string{admin.MemberID, editor.MemberID},
		Schedule:    &workitemmodel.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-10"},
		Values: map[string]json.RawMessage{
			"severity":   json.RawMessage(`"s1"`),
			"modules":    json.RawMessage(`["m1","m2"]`),
			"urgent":     json.RawMessage(`true`),
			"window":     json.RawMessage(`{"startDate":"2026-12-02","endDate":"2026-12-08"}`),
			"secret_col": json.RawMessage(`"绝密信息"`),
		},
		InitialLinks: []workitemmodel.CreateRecordInitialLink{
			{RelationID: "parent_req", Direction: "reverse", RecordID: visibleReq.ID},
			{RelationID: "relates_req", Direction: "forward", RecordID: visibleReq.ID},
			{RelationID: "relates_req", Direction: "forward", RecordID: hiddenReq.ID},
		},
	}, "")
	must(t, err)

	columns := []string{"__title", "__parent", "__assignees", "__schedule", "severity", "modules", "urgent", "window", "__relation.relates_req"}

	// 1. Export as importable XLSX (admin)
	xlsxRes, err := repo.WorkItemQuery.ExportRecords(ctx, workItemQueryCaller(admin), project.ID, workitemqueryfixture.RecordExportInput{
		RecordIDs:  []string{bug1.ID},
		Columns:    columns,
		Format:     "xlsx",
		Importable: true,
	})
	must(t, err)
	if xlsxRes.ContentType != importexportbiz.RecordImportContentTypeXLSX || xlsxRes.Filename != "work-items.xlsx" || xlsxRes.Count != 1 {
		t.Fatalf("unexpected xlsx export metadata: %+v", xlsxRes)
	}
	var streamed [][]string
	must(t, importexport.StreamRecordImportFile("xlsx", bytes.NewReader(xlsxRes.Content), func(_ int, cells []string) error {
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
	csvRes, err := repo.WorkItemQuery.ExportRecords(ctx, workItemQueryCaller(editor), project.ID, workitemqueryfixture.RecordExportInput{
		RecordIDs:  []string{bug1.ID},
		Columns:    editorCols,
		Format:     "csv",
		Importable: true,
	})
	must(t, err)
	var csvStreamed [][]string
	must(t, importexport.StreamRecordImportFile("csv", bytes.NewReader(csvRes.Content), func(_ int, cells []string) error {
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
	plainXlsx, err := repo.WorkItemQuery.ExportRecords(ctx, workItemQueryCaller(admin), project.ID, workitemqueryfixture.RecordExportInput{
		RecordIDs: []string{bug1.ID},
		Columns:   []string{"__title", "severity"},
		Format:    "xlsx",
	})
	must(t, err)
	var plainRows [][]string
	must(t, importexport.StreamRecordImportFile("xlsx", bytes.NewReader(plainXlsx.Content), func(_ int, cells []string) error {
		plainRows = append(plainRows, cells)
		return nil
	}))
	if len(plainRows) != 2 || plainRows[0][0] != "名称" || plainRows[0][1] != "严重程度" || plainRows[1][0] != "可导入导出测试" {
		t.Fatalf("unexpected non-importable xlsx rows: %#v", plainRows)
	}
}
