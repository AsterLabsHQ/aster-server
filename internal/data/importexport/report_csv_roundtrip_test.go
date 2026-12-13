package importexport

import (
	"bytes"
	"encoding/csv"
	"slices"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

func TestCSVUsesPhysicalLinesAndRestoresOnlyVersionedReportEscapes(t *testing.T) {
	var numbers []int
	var result [][]string
	ordinary := "__title,other\r\n\r\n\"title\r\ncontinued\",literal\r\n\r\n'=literal,more\r\n"
	if err := StreamRecordImportFile(importexportbiz.RecordImportFormatCSV, strings.NewReader(ordinary), func(line int, cells []string) error {
		numbers = append(numbers, line)
		result = append(result, cells)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(numbers, []int{1, 3, 6}) || result[2][0] != "'=literal" {
		t.Fatalf("physical lines or raw apostrophe changed: %v %#v", numbers, result)
	}

	raw := []string{"=literal", "'=already quoted", "\t-17", "-42", "'normal"}
	var report bytes.Buffer
	writer := csv.NewWriter(&report)
	if err := writer.WriteAll([][]string{
		{"title", "description", "column3", "column4", "column5", csvReport1904Marker + ":" + importexportbiz.ImportColError},
		buildImportErrorReportRow(raw, 6, 5, "detail", true),
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.String(), "'=literal") || !strings.Contains(report.String(), "''=already quoted") {
		t.Fatalf("spreadsheet cells were not escaped: %q", report.String())
	}
	var date1904 bool
	if err := streamRecordImportFile(t.Context(), importexportbiz.RecordImportFormatCSV, &report, &date1904, func(line int, cells []string) error {
		if line == 2 && !slices.Equal(cells[:5], raw) {
			t.Fatalf("report changed original cells: %#v", cells)
		}
		return nil
	}); err != nil || !date1904 {
		t.Fatalf("report date system: %v, %v", date1904, err)
	}
}

func TestFullWidthImportReportsKeepOneDiagnosticColumn(t *testing.T) {
	headers := make([]string, importexportbiz.MaxRecordImportColumns+1)
	for i := range importexportbiz.MaxRecordImportColumns {
		headers[i] = "value"
	}
	headers[0] = "__title"
	headers[importexportbiz.MaxRecordImportColumns] = csvReportMarker + ":" + importexportbiz.ImportColError
	var csvReport bytes.Buffer
	if err := csv.NewWriter(&csvReport).WriteAll([][]string{headers, headers}); err != nil {
		t.Fatal(err)
	}
	f := excelize.NewFile()
	defer f.Close()
	headers[importexportbiz.MaxRecordImportColumns] = importexportbiz.ImportColError
	if err := f.SetSheetRow("Sheet1", "A1", &headers); err != nil {
		t.Fatal(err)
	}
	if err := f.SetSheetRow("Sheet1", "A2", &headers); err != nil {
		t.Fatal(err)
	}
	xlsxReport, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		format string
		report *bytes.Buffer
	}{{importexportbiz.RecordImportFormatCSV, &csvReport}, {importexportbiz.RecordImportFormatXLSX, xlsxReport}} {
		t.Run(tc.format, func(t *testing.T) {
			rows := 0
			err := StreamRecordImportFile(tc.format, tc.report, func(_ int, cells []string) error {
				rows++
				if len(cells) != importexportbiz.MaxRecordImportColumns+1 {
					t.Fatalf("report width = %d", len(cells))
				}
				return nil
			})
			if err != nil || rows != 2 {
				t.Fatalf("report round trip: rows=%d, err=%v", rows, err)
			}
		})
	}
}

func TestXLSXPreservesDateSystemForMappedDateCells(t *testing.T) {
	f := excelize.NewFile()
	defer f.Close()
	use1904 := true
	if err := f.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &use1904}); err != nil {
		t.Fatal(err)
	}
	if err := f.SetCellValue("Sheet1", "A1", 0.9999999); err != nil {
		t.Fatal(err)
	}
	workbook, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	var date1904 bool
	err = streamRecordImportFile(t.Context(), importexportbiz.RecordImportFormatXLSX, workbook, &date1904, func(_ int, cells []string) error {
		got, err := parseImportDate(cells[0], date1904)
		if err != nil || got != "1904-01-01" {
			t.Fatalf("XLSX date system = %t, got %q, %v", date1904, got, err)
		}
		return nil
	})
	if err != nil || !date1904 {
		t.Fatalf("date system lost: %v, %v", date1904, err)
	}
}
