package importexport

import (
	"encoding/json"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestXLSXImportUsesDisplayedPercentagePrecision(t *testing.T) {
	custom := "0.0%"
	for _, tc := range []struct {
		name  string
		style excelize.Style
		want  string
	}{
		{"whole percent", excelize.Style{NumFmt: 9}, "13"},
		{"two decimal places", excelize.Style{NumFmt: 10}, "12.63"},
		{"custom one decimal place", excelize.Style{CustomNumFmt: &custom}, "12.6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workbook := excelize.NewFile()
			t.Cleanup(func() { _ = workbook.Close() })
			if err := workbook.SetCellValue("Sheet1", "A1", 0.12626); err != nil {
				t.Fatal(err)
			}
			style, err := workbook.NewStyle(&tc.style)
			if err != nil {
				t.Fatal(err)
			}
			if err := workbook.SetCellStyle("Sheet1", "A1", "A1", style); err != nil {
				t.Fatal(err)
			}
			field := Field{Kind: "percentage", ValidateValue: func(json.RawMessage) error { return nil }}
			display, err := workbook.GetCellValue("Sheet1", "A1")
			if err != nil {
				t.Fatal(err)
			}
			displayValue, err := parseImportDecimal(field, display)
			if err != nil || string(displayValue) != tc.want {
				t.Fatalf("fixture displays %q, giving %s (%v), want %s", display, displayValue, err, tc.want)
			}
			var imported json.RawMessage
			data, err := workbook.WriteToBuffer()
			if err != nil {
				t.Fatal(err)
			}
			err = StreamRecordImportFileContext(t.Context(), RecordImportFormatXLSX, data, func(_ int, cells []string) error {
				value, parseErr := parseImportDecimal(field, cells[0])
				imported = value
				return parseErr
			})
			if err != nil || string(imported) != tc.want {
				t.Fatalf("imported %s (%v), want displayed %s", imported, err, tc.want)
			}
		})
	}
}
