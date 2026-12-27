package importexport_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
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
)

func buildTestImportXLSX(t *testing.T, rows [][]any) []byte {
	t.Helper()
	file := excelize.NewFile()
	defer func() { _ = file.Close() }()
	for r, row := range rows {
		for c, val := range row {
			cell, err := excelize.CoordinatesToCellName(c+1, r+1)
			must(t, err)
			must(t, file.SetCellValue("Sheet1", cell, val))
		}
	}
	var buf bytes.Buffer
	must(t, file.Write(&buf))
	return buf.Bytes()
}

func TestRecordImportSessionUploadMappingAndFieldTypesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	zhouMember, err := repo.Identity.SetTenantMemberLogin(ctx, testSubject(admin), editor.MemberID, "zhou.dev")
	must(t, err)
	if zhouMember.Name == "" {
		t.Fatal("expected demo member zhou to have a display name")
	}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入会话与字段解析空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "imp_note", Key: "imp_note", Name: "导入备注", Kind: "text"},
		configmodel.ProjectField{ID: "imp_desc", Key: "imp_desc", Name: "导入详情", Kind: "rich_text"},
		configmodel.ProjectField{ID: "imp_homepage", Key: "imp_homepage", Name: "导入文档链接", Kind: "url"},
		configmodel.ProjectField{ID: "imp_score", Key: "imp_score", Name: "导入评分", Kind: "number"},
		configmodel.ProjectField{ID: "imp_progress", Key: "imp_progress", Name: "导入进度", Kind: "percentage"},
		configmodel.ProjectField{ID: "imp_urgent", Key: "imp_urgent", Name: "导入紧急", Kind: "boolean"},
		configmodel.ProjectField{ID: "imp_found_at", Key: "imp_found_at", Name: "导入发现日期", Kind: "date"},
		configmodel.ProjectField{ID: "imp_window", Key: "imp_window", Name: "导入窗口期", Kind: "date_range"},
		configmodel.ProjectField{ID: "imp_severity", Key: "imp_severity", Name: "导入严重程度", Kind: "select",
			Options: []configmodel.Option{{ID: "s1", Label: "致命"}, {ID: "s2", Label: "一般"}}},
		configmodel.ProjectField{ID: "imp_modules", Key: "imp_modules", Name: "导入模块", Kind: "multi_select",
			Options: []configmodel.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "接口"}}},
		configmodel.ProjectField{ID: "imp_reviewer", Key: "imp_reviewer", Name: "导入复核人", Kind: "member"},
		configmodel.ProjectField{ID: "imp_watchers", Key: "imp_watchers", Name: "导入关注人", Kind: "multi_member"},
		configmodel.ProjectField{ID: "imp_labels", Key: "imp_labels", Name: "导入标签", Kind: "tags"},
		configmodel.ProjectField{ID: "imp_steps", Key: "imp_steps", Name: "导入步骤", Kind: "compound", CompoundLayout: "list",
			Children: []configmodel.CompoundFieldChild{
				{ID: "action", Name: "操作", Kind: "text", Required: true},
				{ID: "done", Name: "完成", Kind: "boolean"},
			}},
		configmodel.ProjectField{ID: "imp_calc_score", Key: "imp_calc_score", Name: "导入自动总分", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{
				ResultKind: "number",
				Expression: configmodel.FormulaExpression{
					Op: "multiply",
					Args: []configmodel.FormulaExpression{
						{Op: "field", FieldID: "imp_score"},
						{Op: "literal", Kind: "number", Value: json.RawMessage("2")},
					},
				},
			}},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "imp_note"},
		configmodel.ProjectFieldBinding{FieldID: "imp_desc"},
		configmodel.ProjectFieldBinding{FieldID: "imp_homepage"},
		configmodel.ProjectFieldBinding{FieldID: "imp_score", DefaultValue: json.RawMessage("10")},
		configmodel.ProjectFieldBinding{FieldID: "imp_progress"},
		configmodel.ProjectFieldBinding{FieldID: "imp_urgent"},
		configmodel.ProjectFieldBinding{FieldID: "imp_found_at"},
		configmodel.ProjectFieldBinding{FieldID: "imp_window"},
		configmodel.ProjectFieldBinding{FieldID: "imp_severity", Required: true},
		configmodel.ProjectFieldBinding{FieldID: "imp_modules"},
		configmodel.ProjectFieldBinding{FieldID: "imp_reviewer"},
		configmodel.ProjectFieldBinding{FieldID: "imp_watchers"},
		configmodel.ProjectFieldBinding{FieldID: "imp_labels"},
		configmodel.ProjectFieldBinding{FieldID: "imp_steps"},
		configmodel.ProjectFieldBinding{FieldID: "imp_calc_score"},
	)
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "relates_req", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "导入解析项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	reqRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "关联目标需求",
	}, "")
	must(t, err)

	// Build XLSX containing native Excel date cell, all field types, an unmapped column, and a formula column.
	// Row 2 uses the exact display names emitted by RecordImportTemplate / importable ExportRecords.
	xlsxBytes := buildTestImportXLSX(t, [][]any{
		{"__title", "__assignees", "__schedule", "legacy_note", "imp_desc", "imp_homepage", "imp_score", "imp_progress", "imp_urgent", "imp_found_at", "imp_window", "imp_severity", "imp_modules", "imp_reviewer", "imp_watchers", "imp_labels", "imp_steps", "__relation.relates_req", "imp_calc_score"},
		{"名称", "执行成员 ID", "排期", "旧备注列", "导入详情", "导入文档链接", "导入评分", "导入进度", "导入紧急", "导入发现日期", "导入窗口期", "导入严重程度", "导入模块", "导入复核人", "导入关注人", "导入标签", "导入步骤", "关联需求", "导入自动总分"},
		{"全字段有效行", admin.MemberID + "|ZHOU.DEV", "2026/12/01 ~ 2026-12-10", "映射备注", "# 详情\n- 行1", "https://ones.example.com/1", "12.5", "85%", "是", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "2026/12/02 ~ 2026/12/08", "致命", "m1|接口", "zhou.dev", admin.MemberID + "|zhou", "P0|回归", `[{"action":"复现","done":true}]`, reqRecord.ID, "25"},
		{"错误行校验", zhouMember.Name, "2026-12-10 ~ 2026-12-01", "备注2", "正常详情", "ftp://bad", "badnum", "120%", "maybe", "not-date", "2026-12-10 ~ 2026-12-01", "", "m1|后端", zhouMember.Name, admin.MemberID + "|" + admin.MemberID, "dup|dup", `[{"done":true}]`, "not-uuid", "99"},
	})

	session, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatXLSX,
		FileName:   "bugs.xlsx",
		Content:    bytes.NewReader(xlsxBytes),
	})
	must(t, err)
	if session.HeaderMode != "id" || session.HeaderRows != 2 || session.TotalRows != 2 || session.MappingRevision != 1 || session.Status != importexport.RecordImportStatusPending {
		t.Fatalf("unexpected created import session: %+v", session)
	}
	if ttl := session.ExpiresAt.Sub(session.CreatedAt); ttl < 6*24*time.Hour || ttl > 8*24*time.Hour {
		t.Fatalf("expected ~7 day session TTL, got %v", ttl)
	}

	fetched, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if fetched.Columns[3].Status != "error" || fetched.Columns[3].ErrorCode != "unknown_column" ||
		fetched.Columns[18].Status != "error" || fetched.Columns[18].ErrorCode != "read_only_field" {
		t.Fatalf("expected unknown_column on col 3 and read_only_field on col 18: %+v %+v", fetched.Columns[3], fetched.Columns[18])
	}

	// Preview while column errors exist must block previewHash and report column errors without writing any records.
	blockedPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if len(blockedPreview.ColumnErrors) != 2 || blockedPreview.CreatableRows != 0 || blockedPreview.PreviewHash != "" {
		t.Fatalf("expected column errors to block preview: %+v", blockedPreview)
	}

	// Stale mapping revision returns 409.
	staleRev := int64(99)
	_, err = importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.UpdateRecordImportMappingInput{
		ExpectedMappingRevision: &staleRev,
		Columns:                 []importexportbiz.RecordImportColumnMappingInput{{Index: 18, Ignored: true}},
	})
	assertImportErrorCode(t, err, http.StatusConflict, "stale_import_mapping_revision")

	// Fix mappings: map col 3 -> imp_note, ignore col 18 (formula).
	expectedRev := int64(1)
	mapped, err := importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.UpdateRecordImportMappingInput{
		ExpectedMappingRevision: &expectedRev,
		Columns: []importexportbiz.RecordImportColumnMappingInput{
			{Index: 3, Target: "imp_note"},
			{Index: 18, Ignored: true},
		},
	})
	must(t, err)
	if mapped.MappingRevision != 2 || mapped.Columns[3].Status != "matched" || mapped.Columns[3].Target != "imp_note" ||
		mapped.Columns[18].Status != "ignored" || !mapped.Columns[18].Ignored {
		t.Fatalf("unexpected updated mapping: %+v", mapped.Columns)
	}

	// Preview again: row 3 valid (1 creatable), row 4 invalid across all bad columns, 0 records written.
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if len(preview.ColumnErrors) != 0 || preview.TotalRows != 2 || preview.CreatableRows != 1 || preview.ErrorRows != 1 ||
		len(preview.PreviewHash) != 64 || preview.ConfigRevision < 1 || preview.MappingRevision != 2 {
		t.Fatalf("unexpected preview summary: %+v", preview)
	}
	errByCol := make(map[string]string)
	for _, re := range preview.RowErrors {
		if re.RowNumber != 4 {
			t.Fatalf("unexpected error on row %d: %+v", re.RowNumber, re)
		}
		errByCol[re.Column] = re.Code
	}
	for col, wantCode := range map[string]string{
		"__assignees":            "invalid_assignee",
		"__schedule":             "invalid_schedule_range",
		"imp_homepage":           "invalid_field_value",
		"imp_score":              "invalid_field_value",
		"imp_progress":           "invalid_field_value",
		"imp_urgent":             "invalid_field_value",
		"imp_found_at":           "invalid_date",
		"imp_window":             "invalid_field_value",
		"imp_severity":           "required_field",
		"imp_modules":            "duplicate_field_option",
		"imp_reviewer":           "invalid_member",
		"imp_watchers":           "duplicate_member",
		"imp_labels":             "invalid_field_value",
		"imp_steps":              "required_field",
		"__relation.relates_req": "invalid_link",
	} {
		if errByCol[col] != wantCode {
			t.Fatalf("row 4 column %q expected code %q, got %q (all=%+v)", col, wantCode, errByCol[col], errByCol)
		}
	}

	// Verify preview did not write any bug records.
	var bugCount int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM records WHERE tenant_id = $1 AND project_id = $2 AND type_id = 'bug'`, admin.TenantID, project.ID).Scan(&bugCount))
	if bugCount != 0 {
		t.Fatalf("preview must not create work items, found %d bugs", bugCount)
	}

	// Updating mapping invalidates previous previewHash.
	remapped, err := importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, admin), project.ID, session.ID, importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 3, Ignored: true}},
	})
	must(t, err)
	if remapped.PreviewHash != "" || remapped.PreviewConfigRevision != nil || remapped.MappingRevision != 3 {
		t.Fatalf("mapping update must invalidate previous preview: %+v", remapped)
	}

	// Verify 7-day expiry hiding + cleanup (preserve updated_at >= created_at and expires_at > created_at).
	_, err = db.ExecContext(ctx, `UPDATE record_import_sessions
		SET created_at = clock_timestamp() - interval '8 days',
			updated_at = clock_timestamp() - interval '8 days',
			expires_at = clock_timestamp() - interval '1 minute'
		WHERE tenant_id = $1 AND id = $2::uuid`, admin.TenantID, session.ID)
	must(t, err)
	_, err = importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	assertImportErrorCode(t, err, http.StatusNotFound, "record_import_not_found")
	cleaned, err := importer.CleanupExpiredRecordImports(ctx)
	must(t, err)
	if cleaned != 1 {
		t.Fatalf("expected CleanupExpiredRecordImports to delete 1 session, deleted %d", cleaned)
	}

	// Verify partial label-header mismatch (>= half match) still recognizes 2-row header, emits warning, and allows preview to pass.
	renamedLabelCSV := "__title,imp_severity,imp_score\n名称,旧严重程度名称,导入评分\n改名模板可导入,致命,20\n"
	warnSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "renamed-label.csv",
		Content:    strings.NewReader(renamedLabelCSV),
	})
	must(t, err)
	if warnSess.HeaderMode != "id" || warnSess.HeaderRows != 2 || warnSess.TotalRows != 1 ||
		warnSess.Columns[1].Status != "matched" || warnSess.Columns[1].WarningCode != "label_header_mismatch" ||
		warnSess.Columns[0].WarningCode != "" || warnSess.Columns[2].WarningCode != "" {
		t.Fatalf("expected 2-row header with label_header_mismatch warning on col 1: %+v", warnSess)
	}
	warnPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, warnSess.ID)
	must(t, err)
	if len(warnPreview.ColumnErrors) != 0 || warnPreview.CreatableRows != 1 || warnPreview.ErrorRows != 0 ||
		len(warnPreview.PreviewHash) != 64 || warnPreview.Columns[1].WarningCode != "label_header_mismatch" {
		t.Fatalf("label_header_mismatch warning must not block preview: %+v", warnPreview)
	}

	// Verify mostly mismatched row 2 (< half: 1/3 match) is treated as a data row (headerRows=1).
	dataRow2CSV := "__title,imp_severity,imp_score\n名称,s1,10\n第二条工作项,s2,20\n"
	dataRow2Sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "single-header.csv",
		Content:    strings.NewReader(dataRow2CSV),
	})
	must(t, err)
	if dataRow2Sess.HeaderMode != "id" || dataRow2Sess.HeaderRows != 1 || dataRow2Sess.TotalRows != 2 {
		t.Fatalf("mostly-mismatched row 2 should be treated as data row: %+v", dataRow2Sess)
	}
	dataRow2Preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, dataRow2Sess.ID)
	must(t, err)
	if dataRow2Preview.CreatableRows != 2 || dataRow2Preview.ErrorRows != 0 {
		t.Fatalf("both data rows should be creatable when headerRows=1: %+v", dataRow2Preview)
	}
}

func TestRecordImportParentReferencesAndCyclesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入父子层级空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "sub_req", Name: "子需求", ReverseName: "父需求", SourceTypeID: "requirement", TargetTypeID: "requirement", Hierarchy: true},
		configmodel.Relation{ID: "parent_req", Name: "包含缺陷", ReverseName: "所属需求", SourceTypeID: "requirement", TargetTypeID: "bug", Hierarchy: true},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "层级导入项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	// Build an existing 9-edge hierarchy chain in DB: r0 -> r1 -> ... -> r9 (ancestor depth of r9 is 9).
	prev, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "链条节点0"}, "")
	must(t, err)
	for i := 1; i <= 9; i++ {
		next, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement",
			Title:  "链条节点",
			InitialLinks: []workitemmodel.CreateRecordInitialLink{
				{RelationID: "sub_req", Direction: "reverse", RecordID: prev.ID},
			},
		}, "")
		must(t, err)
		prev = next
	}
	deepParent := prev

	// Requirement CSV rows 3..14:
	// row 3: existing depth-9 parent (depth 10 OK)
	// row 4: #3 (depth 11 -> record_hierarchy_too_deep)
	// row 5: forward ref #6 (OK), row 6: standalone (OK)
	// row 7: #8, row 8: #7 (2-cycle -> record_hierarchy_cycle)
	// row 9: #7 (tail into cycle -> parent_row_has_errors)
	// row 10: #10 (self-cycle -> record_hierarchy_cycle)
	// row 11: #99 (missing -> invalid_parent_reference)
	// row 12: >200 char title (invalid_title), row 13: #12, row 14: #13 (cascading parent_row_has_errors)
	longTitle := strings.Repeat("超", 205)
	csvContent := strings.Join([]string{
		"__title,__parent",
		"名称,父工作项",
		"挂接深度10有效," + deepParent.ID,
		"挂接深度11超限,#3",
		"前向引用子项,#6",
		"被前向引用的父项,",
		"环节点A,#8",
		"环节点B,#7",
		"指向环的子项,#7",
		"自引用行,#10",
		"不存在的行引用,#99",
		longTitle + ",",
		"级联子项,#12",
		"级联孙项,#13",
	}, "\n") + "\n"

	session, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "requirement",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "reqs.csv",
		Content:    strings.NewReader(csvContent),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, session.ID)
	must(t, err)
	if preview.TotalRows != 12 || preview.CreatableRows != 3 || preview.ErrorRows != 9 || len(preview.PreviewHash) != 64 {
		t.Fatalf("unexpected hierarchy preview counts: total=%d creatable=%d errors=%d hash=%q rowErrors=%+v",
			preview.TotalRows, preview.CreatableRows, preview.ErrorRows, preview.PreviewHash, preview.RowErrors)
	}
	errByRow := make(map[int]string)
	for _, e := range preview.RowErrors {
		errByRow[e.RowNumber] = e.Code
	}
	wantByRow := map[int]string{
		4:  "record_hierarchy_too_deep",
		7:  "record_hierarchy_cycle",
		8:  "record_hierarchy_cycle",
		9:  "parent_row_has_errors",
		10: "record_hierarchy_cycle",
		11: "invalid_parent_reference",
		12: "invalid_title",
		13: "parent_row_has_errors",
		14: "parent_row_has_errors",
	}
	for rowNum, wantCode := range wantByRow {
		if errByRow[rowNum] != wantCode {
			t.Fatalf("row %d expected %q, got %q (all=%+v)", rowNum, wantCode, errByRow[rowNum], preview.RowErrors)
		}
	}

	// Bug type only allows requirement -> bug (no bug -> bug self-hierarchy): #rowNumber and bug parent ID must fail.
	existingBug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "已有缺陷"}, "")
	must(t, err)
	bugCSV := strings.Join([]string{
		"__title,__parent",
		"名称,父工作项",
		"挂接需求有效," + deepParent.ID,
		"同文件缺陷父引用,#3",
		"已有缺陷作父项," + existingBug.ID,
	}, "\n") + "\n"
	bugSession, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "bugs.csv",
		Content:    strings.NewReader(bugCSV),
	})
	must(t, err)
	bugPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, bugSession.ID)
	must(t, err)
	if bugPreview.CreatableRows != 1 || bugPreview.ErrorRows != 2 {
		t.Fatalf("unexpected bug hierarchy preview: %+v", bugPreview)
	}
	for _, re := range bugPreview.RowErrors {
		if re.Code != "invalid_hierarchy_parent_type" {
			t.Fatalf("expected invalid_hierarchy_parent_type, got %+v", re)
		}
	}
}

func TestRecordImportPermissionsAndPrivacyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	crossSpace := repo.CrossSpace
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	editor2 := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	adminGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "导入权限机密组", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入权限与隐私空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "secret_field", Key: "secret_field", Name: "机密字段", Kind: "text"},
		configmodel.ProjectField{ID: "write_locked", Key: "write_locked", Name: "审核意见", Kind: "text"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "secret_field", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
		configmodel.ProjectFieldBinding{FieldID: "write_locked", WriteGroupIDs: []string{adminGroup.ID}},
	)
	draft.Types[0].CrossSpaceFields = []configmodel.ProjectCrossSpaceFieldDefinition{{
		ID: "delivery", Name: "跨空间交付", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"},
	}}
	draft.Types[1].Visibility = "participants"
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "parent_req", Name: "包含缺陷", ReverseName: "所属需求", SourceTypeID: "requirement", TargetTypeID: "bug", Hierarchy: true},
		configmodel.Relation{ID: "relates_req", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
	)
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "权限导入主项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	// Peer project with a participants-only bug type for cross-space non-disclosure testing.
	peerSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "对端隐私空间")
	must(t, err)
	peerDraft := projectfixture.SampleDefinition()
	peerDraft.Revision = 1
	peerDraft.Types[0].Visibility = "participants"
	peerRelease, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), peerSpace.ID, peerDraft)
	must(t, err)
	peerProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "对端隐私项目", SpaceID: peerSpace.ID, TemplateID: peerRelease.ID, TemplateRevision: peerRelease.Revision})
	must(t, err)

	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor2.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), peerProject.ID, editor.MemberID, "editor")
	must(t, err)

	// Active cross-space relation + field binding.
	csRel, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: peerProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	csRel, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peerSpace.ID, csRel.ID, csRel.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: csRel.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)

	// 1. Viewer cannot create an import session.
	_, err = importer.CreateRecordImport(ctx, importExportActorForTest(t, editor2), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileFormat: "csv", FileName: "v.csv", Content: strings.NewReader("__title\n名称\n测试\n"),
	})
	assertImportErrorCode(t, err, http.StatusForbidden, "project_read_only")

	// Promote editor2 to editor so we can test cross-editor session isolation below.
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor2.MemberID, "editor")
	must(t, err)

	// 2. A readable column reports a write denial. An unreadable target looks missing.
	permCSV := "__title,write_locked,secret_field\n名称,审核意见,任意标题\n测试行,值1,值2\n"
	permSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, editor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileFormat: "csv", FileName: "perm.csv", Content: strings.NewReader(permCSV),
	})
	must(t, err)
	if permSess.Columns[1].Status != "error" || permSess.Columns[1].ErrorCode != "field_write_forbidden" ||
		permSess.Columns[2].Status != "error" || permSess.Columns[2].ErrorCode != "unknown_column" {
		t.Fatalf("expected a write denial on col 1 and an unknown target on col 2: %+v", permSess.Columns)
	}
	if permSess.Columns[2].Target != "" || permSess.Columns[2].TargetName != "" || permSess.Columns[2].TargetKind != "" || strings.Contains(permSess.Columns[2].ErrorMessage, "机密字段") {
		t.Fatalf("hidden field leaked metadata: %+v", permSess.Columns[2])
	}
	permPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, editor), project.ID, permSess.ID)
	must(t, err)
	if len(permPreview.ColumnErrors) != 2 || permPreview.CreatableRows != 0 || permPreview.PreviewHash != "" {
		t.Fatalf("forbidden columns must block preview: %+v", permPreview)
	}

	// Name-mode header guessing hidden field name must produce identical unknown_column as nonexistent field.
	guessCSV := "名称,机密字段,完全不存在的字段\n行1,a,b\n"
	guessSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, editor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileFormat: "csv", FileName: "guess.csv", Content: strings.NewReader(guessCSV),
	})
	must(t, err)
	if guessSess.Columns[1].ErrorCode != "unknown_column" || guessSess.Columns[2].ErrorCode != "unknown_column" {
		t.Fatalf("hidden field name must be indistinguishable from unknown column: %+v", guessSess.Columns)
	}

	// 3. Non-disclosure of invisible vs non-existent referenced work items across __parent, __relation, __cross_space.
	visibleReq, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "可见需求", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	hiddenReq, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "不可见需求",
	}, "")
	must(t, err)
	visiblePeer, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peerProject.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "可见对端", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	hiddenPeer, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peerProject.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "不可见对端",
	}, "")
	must(t, err)
	const nonexistentID = "01961409-0ed9-720a-902a-999999999999"

	// Rows 3/4 compare hidden and absent parents, rows 5/6 ordinary links, and rows 7/8 cross-space links.
	// Row 9 has writable links. Row 10 needs complete hierarchy authority.
	privacyCSV := strings.Join([]string{
		"__title,__parent,__relation.relates_req,__cross_space.delivery",
		"名称,父工作项,关联需求,跨空间交付",
		"隐藏父项," + hiddenReq.ID + ",,",
		"不存在父项," + nonexistentID + ",,",
		"隐藏关联,," + hiddenReq.ID + ",",
		"不存在关联,," + nonexistentID + ",",
		"隐藏跨空间,,," + hiddenPeer.ID,
		"不存在跨空间,,," + nonexistentID,
		"可见关联和跨空间,," + visibleReq.ID + "," + visiblePeer.ID,
		"可见父项," + visibleReq.ID + ",,",
	}, "\n") + "\n"

	privSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, editor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileFormat: "csv", FileName: "privacy.csv", Content: strings.NewReader(privacyCSV),
	})
	must(t, err)
	privPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, editor), project.ID, privSess.ID)
	must(t, err)
	if privPreview.CreatableRows != 1 || privPreview.ErrorRows != 7 {
		t.Fatalf("unexpected privacy preview counts: %+v", privPreview)
	}
	rowErr := make(map[int]importexportbiz.RecordImportRowError)
	for _, e := range privPreview.RowErrors {
		rowErr[e.RowNumber] = e
	}
	if rowErr[10].Column != "__parent" || rowErr[10].Code != "record_hierarchy_write_forbidden" {
		t.Fatalf("visible parent needs complete hierarchy authority: %+v", rowErr[10])
	}
	for _, pair := range [][2]int{{3, 4}, {5, 6}, {7, 8}} {
		a, b := rowErr[pair[0]], rowErr[pair[1]]
		if a.Code != "record_not_found" || a.Code != b.Code || a.Message != b.Message || a.Column != b.Column {
			t.Fatalf("invisible vs nonexistent error mismatch for rows %v: invisible=%+v nonexistent=%+v", pair, a, b)
		}
	}

	// 4. Session ownership isolation: editor2 cannot GET/PUT/Preview editor's session; admin can GET only.
	_, err = importer.RecordImport(ctx, importExportActorForTest(t, editor2), project.ID, privSess.ID)
	assertImportErrorCode(t, err, http.StatusNotFound, "record_import_not_found")
	_, err = importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, editor2), project.ID, privSess.ID, importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 1, Ignored: true}},
	})
	assertImportErrorCode(t, err, http.StatusNotFound, "record_import_not_found")
	_, err = importer.PreviewRecordImport(ctx, importExportActorForTest(t, editor2), project.ID, privSess.ID)
	assertImportErrorCode(t, err, http.StatusNotFound, "record_import_not_found")

	adminRead, err := importer.RecordImport(ctx, importExportActorForTest(t, admin), project.ID, privSess.ID)
	must(t, err)
	if adminRead.ID != privSess.ID {
		t.Fatalf("project admin should be able to view session: %+v", adminRead)
	}
	_, err = importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, privSess.ID)
	assertImportErrorCode(t, err, http.StatusNotFound, "record_import_not_found")

	// 5. Application principal scopes & __assignees restriction.
	readScopes := []string{"work_items:read"}
	readApp, err := repo.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "只读导入应用", Visibility: "private", Scopes: readScopes})
	must(t, err)
	readInst, err := repo.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: readApp.ID, Scopes: readScopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, readInst.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	readAppActor := issueEventTestPrincipal(t, repo, readInst, readScopes)
	_, err = importer.CreateRecordImport(ctx, importExportActorForTest(t, readAppActor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileFormat: "csv", FileName: "app.csv", Content: strings.NewReader("__title\n名称\n测试\n"),
	})
	assertImportErrorCode(t, err, http.StatusForbidden, "insufficient_scope")

	writeScopes := []string{"work_items:write"}
	writeApp, err := repo.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "可写导入应用", Visibility: "private", Scopes: writeScopes})
	must(t, err)
	writeInst, err := repo.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: writeApp.ID, Scopes: writeScopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, writeInst.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	writeAppActor := issueEventTestPrincipal(t, repo, writeInst, writeScopes)

	appSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, writeAppActor), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileFormat: "csv", FileName: "app.csv", Content: strings.NewReader("__title,__assignees\n名称,执行成员 ID\n应用导入行," + admin.MemberID + "\n"),
	})
	must(t, err)
	if appSess.Columns[1].Status != "error" || appSess.Columns[1].ErrorCode != "field_write_forbidden" {
		t.Fatalf("application must get field_write_forbidden on __assignees: %+v", appSess.Columns)
	}
	appBlocked, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, writeAppActor), project.ID, appSess.ID)
	must(t, err)
	if len(appBlocked.ColumnErrors) != 1 || appBlocked.PreviewHash != "" {
		t.Fatalf("application preview with __assignees must be blocked: %+v", appBlocked)
	}
	_, err = importer.UpdateRecordImportMapping(ctx, importExportActorForTest(t, writeAppActor), project.ID, appSess.ID, importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 1, Ignored: true}},
	})
	must(t, err)
	appOK, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, writeAppActor), project.ID, appSess.ID)
	must(t, err)
	if len(appOK.ColumnErrors) != 0 || appOK.CreatableRows != 1 || len(appOK.PreviewHash) != 64 {
		t.Fatalf("application preview after ignoring __assignees should succeed: %+v", appOK)
	}
}
