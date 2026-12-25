package importexport

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

func TestRecordImportCSVStreamingAndLimits(t *testing.T) {
	// UTF-8 with BOM + quoted comma + embedded newline
	bomCSV := "\xEF\xBB\xBF__title,priority\n名称,优先级\n\"修复,登录\n问题\",high\n"
	var rows [][]string
	if err := StreamRecordImportFile("csv", strings.NewReader(bomCSV), func(_ int, cells []string) error {
		rows = append(rows, cells)
		return nil
	}); err != nil {
		t.Fatalf("BOM CSV failed: %v", err)
	}
	if len(rows) != 3 || rows[0][0] != "__title" || rows[2][0] != "修复,登录\n问题" || rows[2][1] != "high" {
		t.Fatalf("unexpected BOM CSV rows: %#v", rows)
	}

	// File > 10 MB rejected without truncation
	oversized := io.LimitReader(infiniteByteReader('a'), importexportbiz.MaxRecordImportBytes+10)
	err := StreamRecordImportFile("csv", oversized, func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusRequestEntityTooLarge, "import_file_too_large")

	// > 200 columns rejected
	tooManyCols := strings.Repeat("c,", importexportbiz.MaxRecordImportColumns) + "extra\n"
	err = StreamRecordImportFile("csv", strings.NewReader(tooManyCols), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "import_column_limit_exceeded")

	// Invalid UTF-8 rejected
	err = StreamRecordImportFile("csv", bytes.NewReader([]byte("__title\n\xff\xfe\n")), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// NUL byte rejected
	err = StreamRecordImportFile("csv", bytes.NewReader([]byte("__title\nabc\x00def\n")), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// Exactly 5000 data rows accepted; 5001 rejected without truncation
	schema := minimalImportSchema()
	var buf5000 bytes.Buffer
	buf5000.WriteString("__title\n名称\n")
	for i := 1; i <= importexportbiz.MaxRecordImportRows; i++ {
		fmt.Fprintf(&buf5000, "item-%d\n", i)
	}
	seen := 0
	mode, headerRows, _, total, err := parseRecordImportStream(schema, "csv", bytes.NewReader(buf5000.Bytes()), func(_ int, _ []string) error {
		seen++
		return nil
	})
	if err != nil || mode != "id" || headerRows != 2 || total != importexportbiz.MaxRecordImportRows || seen != importexportbiz.MaxRecordImportRows {
		t.Fatalf("5000 rows failed: mode=%s headerRows=%d total=%d seen=%d err=%v", mode, headerRows, total, seen, err)
	}

	buf5000.WriteString("item-5001\n")
	_, _, _, _, err = parseRecordImportStream(schema, "csv", bytes.NewReader(buf5000.Bytes()), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "import_row_limit_exceeded")

	// Empty file rejected
	_, _, _, _, err = parseRecordImportStream(schema, "csv", strings.NewReader(""), nil)
	assertImportError(t, err, http.StatusBadRequest, "empty_import_file")
}

func TestRecordImportXLSXStreamingAndDateCells(t *testing.T) {
	file := excelize.NewFile()
	defer func() { _ = file.Close() }()
	// Put a hidden _options sheet first to ensure parser picks the visible sheet
	if err := file.SetSheetName("Sheet1", recordImportOptionsSheetName); err != nil {
		t.Fatal(err)
	}
	if err := file.SetSheetVisible(recordImportOptionsSheetName, false); err != nil {
		t.Fatal(err)
	}
	if _, err := file.NewSheet("数据"); err != nil {
		t.Fatal(err)
	}
	if err := file.SetSheetRow("数据", "A1", &[]any{"__title", "due", "custom_dt"}); err != nil {
		t.Fatal(err)
	}
	if err := file.SetSheetRow("数据", "A2", &[]any{"名称", "截止日期", "自定义时间"}); err != nil {
		t.Fatal(err)
	}
	if err := file.SetCellValue("数据", "A3", "任务一"); err != nil {
		t.Fatal(err)
	}
	if err := file.SetCellValue("数据", "B3", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	customFmt := "yyyy/mm/dd hh:mm:ss"
	dtStyle, err := file.NewStyle(&excelize.Style{CustomNumFmt: &customFmt})
	if err != nil {
		t.Fatal(err)
	}
	if err := file.SetCellValue("数据", "C3", time.Date(2026, 12, 5, 14, 30, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := file.SetCellStyle("数据", "C3", "C3", dtStyle); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := file.Write(&buf); err != nil {
		t.Fatal(err)
	}

	var rows [][]string
	if err := StreamRecordImportFile("xlsx", bytes.NewReader(buf.Bytes()), func(_ int, cells []string) error {
		rows = append(rows, cells)
		return nil
	}); err != nil {
		t.Fatalf("XLSX stream failed: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %#v", rows)
	}
	gotDate, err := ParseImportDate(rows[2][1])
	if err != nil || gotDate != "2026-12-01" {
		t.Fatalf("native Excel date cell %q parsed as %q err=%v", rows[2][1], gotDate, err)
	}
	gotDateTime, err := ParseImportDate(rows[2][2])
	if err != nil || gotDateTime != "2026-12-05" {
		t.Fatalf("custom Excel datetime cell %q parsed as %q err=%v", rows[2][2], gotDateTime, err)
	}

	// ParseImportDate additional formats
	for input, want := range map[string]string{
		"2026-12-01":                "2026-12-01",
		"2026/12/01":                "2026-12-01",
		"2026/1/5":                  "2026-01-05",
		"2026-12-01 15:04:05":       "2026-12-01",
		"2026/12/01 15:04":          "2026-12-01",
		"2026-12-01T08:30:00+08:00": "2026-12-01",
		"46357":                     "2026-12-01",
	} {
		got, err := ParseImportDate(input)
		if err != nil || got != want {
			t.Fatalf("ParseImportDate(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, bad := range []string{"", "not-a-date", "2026-02-30", "2026-13-01", "-5"} {
		if got, err := ParseImportDate(bad); err == nil {
			t.Fatalf("ParseImportDate(%q) unexpectedly succeeded with %q", bad, got)
		}
	}

	// Corrupt xlsx rejected
	err = StreamRecordImportFile("xlsx", strings.NewReader("not-a-zip"), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// XLSX > 200 columns rejected
	wide := excelize.NewFile()
	defer func() { _ = wide.Close() }()
	wideRow := make([]any, importexportbiz.MaxRecordImportColumns+1)
	for i := range wideRow {
		wideRow[i] = fmt.Sprintf("c%d", i)
	}
	if err := wide.SetSheetRow("Sheet1", "A1", &wideRow); err != nil {
		t.Fatal(err)
	}
	var wideBuf bytes.Buffer
	if err := wide.Write(&wideBuf); err != nil {
		t.Fatal(err)
	}
	err = StreamRecordImportFile("xlsx", bytes.NewReader(wideBuf.Bytes()), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "import_column_limit_exceeded")

	// XLSX > 5000 data rows rejected
	tall := excelize.NewFile()
	defer func() { _ = tall.Close() }()
	sw, err := tall.NewStreamWriter("Sheet1")
	if err != nil {
		t.Fatal(err)
	}
	if err := sw.SetRow("A1", []any{"__title"}); err != nil {
		t.Fatal(err)
	}
	if err := sw.SetRow("A2", []any{"名称"}); err != nil {
		t.Fatal(err)
	}
	for r := 1; r <= importexportbiz.MaxRecordImportRows+1; r++ {
		cell, _ := excelize.CoordinatesToCellName(1, r+2)
		if err := sw.SetRow(cell, []any{fmt.Sprintf("r-%d", r)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := sw.Flush(); err != nil {
		t.Fatal(err)
	}
	var tallBuf bytes.Buffer
	if err := tall.Write(&tallBuf); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err = parseRecordImportStream(minimalImportSchema(), "xlsx", bytes.NewReader(tallBuf.Bytes()), nil)
	assertImportError(t, err, http.StatusBadRequest, "import_row_limit_exceeded")
}

func TestRecordImportHeaderMatching(t *testing.T) {
	schema := minimalImportSchema()
	schema.addTarget(recordImportTarget{ID: "dup_a", Name: "重复名称", Category: "field", FieldKind: "text", Writable: true})
	schema.addTarget(recordImportTarget{ID: "dup_b", Name: "重复名称", Category: "field", FieldKind: "text", Writable: true})
	schema.addTarget(recordImportTarget{ID: "calc", Name: "计算字段", Category: "field", FieldKind: "formula", ReadOnlyReason: "公式字段为自动计算只读字段，不能导入"})
	schema.addTarget(recordImportTarget{ID: "secret", Name: "机密薪资", Category: "field", FieldKind: "number", Hidden: true, ForbiddenReason: "当前身份没有该字段的写权限"})
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColID, Name: "工作项 ID", Category: "readonly_builtin", FieldKind: "readonly", ReadOnlyReason: "系统只读列不能导入"})
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColError, Name: "错误说明", Category: "annotation", FieldKind: "annotation"})

	// 1. ID headers with 2-row template + annotation + hidden field + formula
	mode, headerRows, cols := matchRecordImportHeaders(schema,
		[]string{"__title", "priority", "calc", "secret", "__import_error"},
		[]string{"名称", "优先级", "计算字段", "自定义", "错误说明"},
	)
	if mode != "id" || headerRows != 2 {
		t.Fatalf("expected id/2, got %s/%d", mode, headerRows)
	}
	if cols[0].Status != "matched" || cols[1].Status != "matched" ||
		cols[2].ErrorCode != "read_only_field" ||
		cols[3].ErrorCode != "unknown_column" || cols[3].Target != "" || cols[3].TargetName != "" || cols[3].TargetKind != "" ||
		!cols[4].Ignored || cols[4].Status != "ignored" {
		t.Fatalf("unexpected ID header match results: %#v", cols)
	}

	// 2. ID headers without display-name row -> row 2 treated as data
	mode, headerRows, _ = matchRecordImportHeaders(schema,
		[]string{"__title", "priority"},
		[]string{"第一个工作项", "高"},
	)
	if mode != "id" || headerRows != 1 {
		t.Fatalf("expected id/1 when row2 is data, got %s/%d", mode, headerRows)
	}

	// 3. Name headers: unique, ambiguous, hidden (must look unknown!), unknown, duplicate mapping
	mode, headerRows, cols = matchRecordImportHeaders(schema,
		[]string{"名称", "优先级", "重复名称", "机密薪资", "不存在", "名称"},
		nil,
	)
	if mode != "name" || headerRows != 1 {
		t.Fatalf("expected name/1, got %s/%d", mode, headerRows)
	}
	if cols[0].ErrorCode != "duplicate_column_mapping" || cols[5].ErrorCode != "duplicate_column_mapping" ||
		cols[1].Status != "matched" || cols[1].Target != "priority" ||
		cols[2].ErrorCode != "ambiguous_column_name" ||
		cols[3].ErrorCode != "unknown_column" ||
		cols[4].ErrorCode != "unknown_column" {
		t.Fatalf("unexpected name header match results: %#v", cols)
	}
}

func TestRecordImportDisplayNameHeaderRecognition(t *testing.T) {
	schema := minimalImportSchema()
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColAssignees, Name: recordExportColumnTitles[importexportbiz.ImportColAssignees], Category: "builtin", FieldKind: "multi_member", Writable: true})
	schema.addTarget(recordImportTarget{ID: "score", Name: "评分", Category: "field", FieldKind: "number", Writable: true})
	schema.addTarget(recordImportTarget{ID: "secret", Name: "机密字段", Category: "field", FieldKind: "text", Hidden: true, ForbiddenReason: "当前身份没有该字段的写权限"})

	// Case 1: All known visible labels match (ignoring surrounding whitespace, case, and full/half-width spaces).
	mode, headerRows, cols := matchRecordImportHeaders(schema,
		[]string{"__title", "__assignees", "priority", "score"},
		[]string{"  名称　", "执行成员　id", "优先级", " 评分 "},
	)
	if mode != "id" || headerRows != 2 {
		t.Fatalf("all-matched case expected id/2, got %s/%d", mode, headerRows)
	}
	for _, col := range cols {
		if col.Status != "matched" || col.WarningCode != "" || col.WarningMessage != "" {
			t.Fatalf("all-matched column should have no warning: %+v", col)
		}
	}

	// Case 2a: Partial mismatch, >= half match (2 of 4 known columns match -> recognized as 2-row header with warnings on mismatched columns).
	mode, headerRows, cols = matchRecordImportHeaders(schema,
		[]string{"__title", "__assignees", "priority", "score"},
		[]string{"名称", "执行人", "旧优先级名称", "评分"},
	)
	if mode != "id" || headerRows != 2 {
		t.Fatalf("half-matched (2/4) expected id/2, got %s/%d", mode, headerRows)
	}
	if cols[0].Status != "matched" || cols[0].WarningCode != "" ||
		cols[3].Status != "matched" || cols[3].WarningCode != "" {
		t.Fatalf("matching columns must remain matched without warning: col0=%+v col3=%+v", cols[0], cols[3])
	}
	for _, idx := range []int{1, 2} {
		if cols[idx].Status != "matched" || cols[idx].ErrorCode != "" ||
			cols[idx].WarningCode != "label_header_mismatch" ||
			cols[idx].WarningMessage != "模板中的名称与当前字段名称不一致，已按字段 ID 匹配" {
			t.Fatalf("mismatched label column %d expected matched+warning, got %+v", idx, cols[idx])
		}
	}

	// Case 2b: Over half match (2 of 3) via parseRecordImportStream: row 2 skipped as header, only row 3 emitted as data.
	overHalfCSV := "__title,priority,score\n名称,旧优先级名称,评分\n有效需求,high,95\n"
	var emitted [][]string
	mode, headerRows, cols, totalRows, err := parseRecordImportStream(schema, "csv", strings.NewReader(overHalfCSV), func(_ int, cells []string) error {
		emitted = append(emitted, cells)
		return nil
	})
	if err != nil || mode != "id" || headerRows != 2 || totalRows != 1 || len(emitted) != 1 || emitted[0][0] != "有效需求" {
		t.Fatalf("over-half stream parse failed: mode=%s headerRows=%d total=%d emitted=%#v err=%v", mode, headerRows, totalRows, emitted, err)
	}
	if cols[1].Status != "matched" || cols[1].WarningCode != "label_header_mismatch" {
		t.Fatalf("expected label_header_mismatch warning on renamed field, got %+v", cols[1])
	}

	// Hidden field must not count as known or emit label_header_mismatch.
	mode, headerRows, cols = matchRecordImportHeaders(schema,
		[]string{"__title", "priority", "secret"},
		[]string{"名称", "旧优先级名称", "任意名称"},
	)
	if mode != "id" || headerRows != 2 || cols[2].WarningCode != "" || cols[2].ErrorCode != "unknown_column" {
		t.Fatalf("hidden field must not leak or receive label warning: mode=%s headerRows=%d col2=%+v", mode, headerRows, cols[2])
	}

	// Re-evaluation after field rename emits warning; ignoring clears warning.
	renamedSchema := minimalImportSchema()
	renamedSchema.byID["priority"] = recordImportTarget{ID: "priority", Name: "缺陷级别", Category: "field", FieldKind: "select", Writable: true}
	reeval := evaluateRecordImportColumnMappings(renamedSchema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "__title", LabelHeader: "名称", Target: "__title", Status: "matched"},
		{Index: 1, RawHeader: "priority", LabelHeader: "优先级", Target: "priority", Status: "matched"},
	})
	if reeval[0].WarningCode != "" || reeval[1].Status != "matched" || reeval[1].WarningCode != "label_header_mismatch" {
		t.Fatalf("expected re-evaluation to emit label_header_mismatch after rename: %+v", reeval)
	}
	ignoredEval := evaluateRecordImportColumnMappings(renamedSchema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "__title", LabelHeader: "名称", Target: "__title", Status: "matched"},
		{Index: 1, RawHeader: "priority", LabelHeader: "优先级", Ignored: true},
	})
	if ignoredEval[1].Status != "ignored" || ignoredEval[1].WarningCode != "" || ignoredEval[1].WarningMessage != "" {
		t.Fatalf("ignoring column must clear warning: %+v", ignoredEval[1])
	}

	// Case 3: Mostly mismatched (< half: 1 of 3 matches) -> treated as data row (headerRows=1, both rows emitted, no warning).
	mostlyMismatchCSV := "__title,priority,score\n名称,high,95\n第二条工作项,low,80\n"
	emitted = nil
	mode, headerRows, cols, totalRows, err = parseRecordImportStream(schema, "csv", strings.NewReader(mostlyMismatchCSV), func(_ int, cells []string) error {
		emitted = append(emitted, cells)
		return nil
	})
	if err != nil || mode != "id" || headerRows != 1 || totalRows != 2 || len(emitted) != 2 || emitted[0][0] != "名称" || emitted[1][0] != "第二条工作项" {
		t.Fatalf("mostly-mismatched (1/3) must treat row 2 as data: mode=%s headerRows=%d total=%d emitted=%#v err=%v", mode, headerRows, totalRows, emitted, err)
	}
	for _, col := range cols {
		if col.LabelHeader != "" || col.WarningCode != "" || col.WarningMessage != "" {
			t.Fatalf("1-row header must not set LabelHeader or warnings: %+v", col)
		}
	}
}

func TestBuildRecordImportXLSXTemplateMetadata(t *testing.T) {
	targets := []recordImportTarget{
		{ID: importexportbiz.ImportColTitle, Name: "名称", Category: "builtin", FieldKind: "text", Required: true, Writable: true},
		{ID: "priority", Name: "优先级", Category: "field", FieldKind: "select", Writable: true,
			Options: []importexportbiz.Option{{ID: "p0", Label: "紧急"}, {ID: "p1", Label: "高"}}},
		{ID: "labels", Name: "标签项", Category: "field", FieldKind: "multi_select", Writable: true,
			Options: []importexportbiz.Option{{ID: "l1", Label: "后端"}, {ID: "l2", Label: "前端"}}},
	}
	content, err := buildRecordImportXLSXTemplate(targets)
	if err != nil {
		t.Fatalf("buildRecordImportXLSXTemplate: %v", err)
	}
	file, err := excelize.OpenReader(bytes.NewReader(content))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer func() { _ = file.Close() }()

	visible, err := file.GetSheetVisible(recordImportOptionsSheetName)
	if err != nil || visible {
		t.Fatalf("expected hidden %s sheet, visible=%v err=%v", recordImportOptionsSheetName, visible, err)
	}
	rows, err := file.GetRows(recordImportSheetName)
	if err != nil || len(rows) != 2 || rows[0][0] != "__title" || rows[0][1] != "priority" || rows[1][1] != "优先级" {
		t.Fatalf("unexpected template rows: %#v err=%v", rows, err)
	}
	optRows, err := file.GetRows(recordImportOptionsSheetName)
	if err != nil || len(optRows) != 2 || optRows[0][0] != "紧急" || optRows[1][1] != "前端" {
		t.Fatalf("unexpected options sheet rows: %#v err=%v", optRows, err)
	}
	validations, err := file.GetDataValidations(recordImportSheetName)
	if err != nil || len(validations) != 2 {
		t.Fatalf("expected 2 data validations (select + multi_select), got %d err=%v", len(validations), err)
	}
	if !strings.Contains(validations[0].Formula1, recordImportOptionsSheetName) ||
		!strings.Contains(validations[1].Formula1, recordImportOptionsSheetName) {
		t.Fatalf("validations did not reference hidden options sheet: %#v", validations)
	}
	comments, err := file.GetComments(recordImportSheetName)
	if err != nil || len(comments) != 1 || comments[0].Cell != "A1" {
		t.Fatalf("expected A1 protection guidance comment, got %#v err=%v", comments, err)
	}
	// Verify sheetProtection element is serialized inside xl/worksheets/sheet1.xml
	zr, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	foundProtection := false
	for _, zf := range zr.File {
		if zf.Name == "xl/worksheets/sheet1.xml" {
			rc, err := zf.Open()
			if err != nil {
				t.Fatal(err)
			}
			xmlBytes, _ := io.ReadAll(rc)
			_ = rc.Close()
			foundProtection = bytes.Contains(xmlBytes, []byte("<sheetProtection"))
		}
	}
	if !foundProtection {
		t.Fatal("expected <sheetProtection> element in sheet1.xml")
	}

	// CSV template check
	csvBytes, err := buildRecordImportCSVTemplate(targets)
	if err != nil {
		t.Fatal(err)
	}
	csvRows, err := csv.NewReader(bytes.NewReader(csvBytes)).ReadAll()
	if err != nil || len(csvRows) != 2 || csvRows[0][0] != "__title" || csvRows[1][0] != "名称" {
		t.Fatalf("unexpected CSV template: %#v err=%v", csvRows, err)
	}
}

func TestRecordImportUpdateHeaderMatchingAndMapping(t *testing.T) {
	buildSchema := func(mode string) recordImportSchemaContext {
		schema := recordImportSchemaContext{
			mode:      mode,
			cellRules: testCellRules(),
			byID:      make(map[string]recordImportTarget),
			byName:    make(map[string][]recordImportTarget),
		}
		isUpdate := mode == importexportbiz.RecordImportModeUpdate
		if isUpdate {
			schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColID, Name: "工作项 ID", Category: "identifier", FieldKind: "identifier", Writable: true})
			schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColCode, Name: "展示编号", Category: "identifier", FieldKind: "identifier", Writable: true})
		} else {
			schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColID, Name: "工作项 ID", Category: "readonly_builtin", FieldKind: "readonly", AutoIgnore: true, ReadOnlyReason: "系统只读列不能导入"})
			schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColCode, Name: "展示编号", Category: "readonly_builtin", FieldKind: "readonly", AutoIgnore: true, ReadOnlyReason: "系统只读列不能导入"})
		}
		schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColTitle, Name: "名称", Category: "builtin", FieldKind: "text", Required: !isUpdate, Writable: true})
		schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColParent, Name: "父工作项", Category: "builtin", FieldKind: "parent", Writable: !isUpdate, ReadOnlyReason: "更新导入不支持修改父工作项"})
		schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColStatus, Name: "状态 ID", Category: "readonly_builtin", FieldKind: "readonly", ReadOnlyReason: "系统只读列不能导入"})
		schema.addTarget(recordImportTarget{ID: "priority", Name: "优先级", Category: "field", FieldKind: "select", Writable: true})
		return schema
	}

	// 1. Update mode with both __id and __code from an importable export: __id matched, __code auto-ignored.
	updSchema := buildSchema(importexportbiz.RecordImportModeUpdate)
	mode, headerRows, cols := matchRecordImportHeaders(updSchema,
		[]string{"__id", "__code", "__title", "priority"},
		[]string{"工作项 ID", "展示编号", "名称", "优先级"},
	)
	if mode != "id" || headerRows != 2 {
		t.Fatalf("expected id/2, got %s/%d", mode, headerRows)
	}
	if cols[0].Status != "matched" || cols[0].Target != importexportbiz.ImportColID ||
		!cols[1].Ignored || cols[1].Status != "ignored" || cols[1].Target != "" ||
		cols[2].Status != "matched" || cols[3].Status != "matched" {
		t.Fatalf("unexpected update auto-match with both identifiers: %+v", cols)
	}
	if errs := recordImportMappingErrors(importexportbiz.RecordImportModeUpdate, cols); len(errs) != 0 {
		t.Fatalf("expected no mapping errors when __id matched and __code auto-ignored: %+v", errs)
	}

	// 2. Update mode with __code alone (name header): matched cleanly.
	mode, headerRows, cols = matchRecordImportHeaders(updSchema, []string{"展示编号", "名称"}, nil)
	if mode != "name" || headerRows != 1 || cols[0].Status != "matched" || cols[0].Target != importexportbiz.ImportColCode {
		t.Fatalf("unexpected update name-header match by code: mode=%s rows=%d cols=%+v", mode, headerRows, cols)
	}

	// 3. Explicit mapping of both __id and __code refuses __code with conflicting_identifier_mapping.
	both := evaluateRecordImportColumnMappings(updSchema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "__id", Target: importexportbiz.ImportColID},
		{Index: 1, RawHeader: "__code", Target: importexportbiz.ImportColCode},
		{Index: 2, RawHeader: "__title", Target: importexportbiz.ImportColTitle},
	})
	if both[0].Status != "matched" || both[1].Status != "error" || both[1].ErrorCode != "conflicting_identifier_mapping" {
		t.Fatalf("expected conflicting_identifier_mapping on __code: %+v", both)
	}

	// 4. Missing identifier column produces missing_identifier_column.
	noID := evaluateRecordImportColumnMappings(updSchema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "__title", Target: importexportbiz.ImportColTitle},
	})
	mappingErrs := recordImportMappingErrors(importexportbiz.RecordImportModeUpdate, noID)
	if len(mappingErrs) != 1 || mappingErrs[0].ErrorCode != "missing_identifier_column" {
		t.Fatalf("expected missing_identifier_column, got %+v", mappingErrs)
	}

	// 5. Creation-only targets (__parent) and __status are read_only_field in update mode.
	ro := evaluateRecordImportColumnMappings(updSchema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "__id", Target: importexportbiz.ImportColID},
		{Index: 1, RawHeader: "__parent", Target: importexportbiz.ImportColParent},
		{Index: 2, RawHeader: "__status", Target: importexportbiz.ImportColStatus},
	})
	if ro[1].ErrorCode != "read_only_field" || ro[2].ErrorCode != "read_only_field" {
		t.Fatalf("expected read_only_field for __parent and __status in update mode: %+v", ro)
	}

	// 6. Create mode auto-ignores exported __id and __code, but refuses explicit mapping of them.
	createSchema := buildSchema(importexportbiz.RecordImportModeCreate)
	_, _, createCols := matchRecordImportHeaders(createSchema,
		[]string{"__id", "__code", "__title"},
		[]string{"工作项 ID", "展示编号", "名称"},
	)
	if !createCols[0].Ignored || createCols[0].Status != "ignored" ||
		!createCols[1].Ignored || createCols[1].Status != "ignored" ||
		createCols[2].Status != "matched" {
		t.Fatalf("create mode must auto-ignore __id and __code: %+v", createCols)
	}
	explicitCreate := evaluateRecordImportColumnMappings(createSchema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "__id", Target: importexportbiz.ImportColID},
		{Index: 1, RawHeader: "__code", Target: importexportbiz.ImportColCode},
	})
	if explicitCreate[0].ErrorCode != "read_only_field" || explicitCreate[1].ErrorCode != "read_only_field" {
		t.Fatalf("explicit __id/__code in create mode must be read_only_field: %+v", explicitCreate)
	}
}

type infiniteByteReader byte

func (b infiniteByteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func minimalImportSchema() recordImportSchemaContext {
	schema := recordImportSchemaContext{
		cellRules: testCellRules(),
		byID:      make(map[string]recordImportTarget),
		byName:    make(map[string][]recordImportTarget),
	}
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColTitle, Name: "名称", Category: "builtin", FieldKind: "text", Required: true, Writable: true})
	schema.addTarget(recordImportTarget{ID: "priority", Name: "优先级", Category: "field", FieldKind: "select", Writable: true})
	return schema
}

func assertImportError(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d/%s, got nil", status, code)
	}
	domain, ok := err.(*Error)
	if !ok || domain.Status != status || domain.Code != code {
		t.Fatalf("got error %#v, want %d/%s", err, status, code)
	}
}
