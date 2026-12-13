package importexport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

func buildMinimalXLSXZip(t *testing.T, overrides map[string]string) []byte {
	t.Helper()
	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets>
</workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>__title</t></is></c></row></sheetData>
</worksheet>`,
	}
	for k, v := range overrides {
		files[k] = v
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestXLSXTempDirCleanedOnOpenFailure(t *testing.T) {
	tmpBase := t.TempDir()
	origBase := xlsxTempBaseDir
	xlsxTempBaseDir = tmpBase
	t.Cleanup(func() { xlsxTempBaseDir = origBase })

	// Create a valid ZIP whose sheet1.xml exceeds UnzipXMLSizeLimit (4 MiB) so excelize spills to TmpDir,
	// alongside malformed workbook XML that forces OpenReader to fail.
	largeSheet := `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		strings.Repeat(" ", 5<<20) + `</sheetData></worksheet>`
	bad := buildMinimalXLSXZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": largeSheet,
		"xl/workbook.xml":          "<workbook><broken",
	})
	err := StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(bad), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	entries, readErr := os.ReadDir(tmpBase)
	if readErr != nil {
		t.Fatalf("read temp base dir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("expected isolated temp dir to be completely cleaned after failed parse, found %d entries", len(entries))
	}
}

func TestXLSXZipPreflightRejectsExcessEntriesAndUncompressedSize(t *testing.T) {
	// Exceed max entry count (512).
	var many bytes.Buffer
	zw := zip.NewWriter(&many)
	for i := 0; i < recordImportMaxZipEntries+5; i++ {
		w, err := zw.Create("f" + string(rune('a'+i%26)) + "/" + strings.Repeat("x", 1) + string(rune('0'+i%10)) + "_" + time.Now().Format("150405") + "_" + strings.Repeat("a", i%3) + "/" + string(rune('A'+(i/26)%26)) + "/" + string(rune('a'+(i/676)%26)))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("1"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	err := StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(many.Bytes()), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// Exceed single-entry uncompressed size limit (32 MiB) via highly compressible spaces.
	hugeEntry := buildMinimalXLSXZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": strings.Repeat(" ", recordImportMaxZipEntryUnzipBytes+1024),
	})
	err = StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(hugeEntry), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")
}

func TestXLSXRowNumberBoundsAndContextCancellation(t *testing.T) {
	// Extreme physical row number must be rejected immediately without iterating.
	extremeRow := buildMinimalXLSXZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="inlineStr"><is><t>__title</t></is></c></row>
  <row r="9000000000000000000"><c r="A9000000000000000000" t="inlineStr"><is><t>x</t></is></c></row>
</sheetData></worksheet>`,
	})
	start := time.Now()
	err := StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(extremeRow), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")
	if time.Since(start) > 2*time.Second {
		t.Fatalf("extreme row number took too long: %v", time.Since(start))
	}

	// Row number above Excel 1,048,576 limit rejected.
	pastMaxRow := buildMinimalXLSXZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="inlineStr"><is><t>__title</t></is></c></row>
  <row r="1048577"><c r="A1048577" t="inlineStr"><is><t>x</t></is></c></row>
</sheetData></worksheet>`,
	})
	err = StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(pastMaxRow), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// Consecutive empty row gap > 1000 rejected immediately.
	largeGap := buildMinimalXLSXZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="inlineStr"><is><t>__title</t></is></c></row>
  <row r="1500"><c r="A1500" t="inlineStr"><is><t>x</t></is></c></row>
</sheetData></worksheet>`,
	})
	err = StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(largeGap), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// Canceled context interrupts immediately.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	normal := buildMinimalXLSXZip(t, nil)
	if err := StreamRecordImportFileContext(ctx, "xlsx", bytes.NewReader(normal), func(_ int, _ []string) error { return nil }); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestXLSXSharedStringAndRowExpansionLimits(t *testing.T) {
	// 1. Oversized single shared string (> 32,767 chars) rejected before cell expansion.
	oversizedSS := buildMinimalXLSXZip(t, map[string]string{
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="1" uniqueCount="1">
  <si><t>` + strings.Repeat("a", recordImportMaxCellRunes+10) + `</t></si>
</sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="s"><v>0</v></c></row>
</sheetData></worksheet>`,
	})
	err := StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(oversizedSS), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")

	// 2. Valid 20 KiB shared string repeated across 40 columns exceeds 512 KiB row expansion limit.
	var rowCells strings.Builder
	for c := 1; c <= 40; c++ {
		colName, _ := excelize.ColumnNumberToName(c)
		rowCells.WriteString(`<c r="` + colName + `1" t="s"><v>0</v></c>`)
	}
	amplified := buildMinimalXLSXZip(t, map[string]string{
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="1" uniqueCount="1">
  <si><t>` + strings.Repeat("x", 20*1024) + `</t></si>
</sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1">` + rowCells.String() + `</row>
</sheetData></worksheet>`,
	})
	err = StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(amplified), func(_ int, _ []string) error { return nil })
	assertImportError(t, err, http.StatusBadRequest, "invalid_import_file")
}

func TestXLSXPercentageFormatScalingAndTemplateStyle(t *testing.T) {
	file := excelize.NewFile()
	defer func() { _ = file.Close() }()

	if err := file.SetSheetRow("Sheet1", "A1", &[]any{"__title", "pct_builtin9", "pct_builtin10", "pct_custom", "pct_text"}); err != nil {
		t.Fatal(err)
	}
	if err := file.SetSheetRow("Sheet1", "A2", &[]any{"名称", "进度1", "进度2", "进度3", "进度4"}); err != nil {
		t.Fatal(err)
	}
	pct9Style, err := file.NewStyle(&excelize.Style{NumFmt: 9}) // 0%
	if err != nil {
		t.Fatal(err)
	}
	pct10Style, err := file.NewStyle(&excelize.Style{NumFmt: 10}) // 0.00%
	if err != nil {
		t.Fatal(err)
	}
	customPctFmt := "0.0%"
	pctCustomStyle, err := file.NewStyle(&excelize.Style{CustomNumFmt: &customPctFmt})
	if err != nil {
		t.Fatal(err)
	}
	_ = file.SetCellValue("Sheet1", "A3", "百分比验证")
	_ = file.SetCellValue("Sheet1", "B3", 0.5)
	_ = file.SetCellStyle("Sheet1", "B3", "B3", pct9Style)
	_ = file.SetCellValue("Sheet1", "C3", 0.125)
	_ = file.SetCellStyle("Sheet1", "C3", "C3", pct10Style)
	_ = file.SetCellValue("Sheet1", "D3", 0.29)
	_ = file.SetCellStyle("Sheet1", "D3", "D3", pctCustomStyle)
	_ = file.SetCellValue("Sheet1", "E3", "85%")

	var buf bytes.Buffer
	if err := file.Write(&buf); err != nil {
		t.Fatal(err)
	}

	var rows [][]string
	if err := StreamRecordImportFileContext(t.Context(), "xlsx", bytes.NewReader(buf.Bytes()), func(_ int, cells []string) error {
		rows = append(rows, cells)
		return nil
	}); err != nil {
		t.Fatalf("stream percentage XLSX: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}
	fieldPct := Field{ID: "progress", Name: "进度", Kind: "percentage", ValidateValue: func(_ json.RawMessage) error { return nil }}
	expected := []struct {
		col  int
		cell string
		json string
	}{
		{1, "50%", "50"},
		{2, "12.5%", "12.5"},
		{3, "29%", "29"},
		{4, "85%", "85"},
	}
	for _, tc := range expected {
		if rows[2][tc.col] != tc.cell {
			t.Fatalf("col %d: got streamed cell %q, want %q", tc.col, rows[2][tc.col], tc.cell)
		}
		got, err := parseImportDecimal(fieldPct, rows[2][tc.col])
		if err != nil || string(got) != tc.json {
			t.Fatalf("col %d: parseImportDecimal(%q) = %s, %v; want %s", tc.col, rows[2][tc.col], string(got), err, tc.json)
		}
	}

	// Exported XLSX template sets text format (@, NumFmt 49) on percentage columns.
	tplBytes, err := buildRecordImportXLSXTemplate([]recordImportTarget{
		{ID: importexportbiz.ImportColTitle, Name: "名称", Category: "builtin", FieldKind: "text", Required: true, Writable: true},
		{ID: "progress", Name: "完成率", Category: "field", FieldKind: "percentage", Writable: true},
	})
	if err != nil {
		t.Fatalf("buildRecordImportXLSXTemplate: %v", err)
	}
	tplFile, err := excelize.OpenReader(bytes.NewReader(tplBytes))
	if err != nil {
		t.Fatalf("open template: %v", err)
	}
	defer func() { _ = tplFile.Close() }()
	styleID, err := tplFile.GetColStyle(recordImportSheetName, "B")
	if err != nil {
		t.Fatalf("GetColStyle: %v", err)
	}
	styleDef, err := tplFile.GetStyle(styleID)
	if err != nil || styleDef == nil || styleDef.NumFmt != 49 {
		t.Fatalf("expected percentage template column to use text format (NumFmt=49), got %+v err=%v", styleDef, err)
	}
}
