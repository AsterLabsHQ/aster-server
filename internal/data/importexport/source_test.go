package importexport

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

func TestRecordImportSourceRegistryOnlySupportsOnes(t *testing.T) {
	supported := SupportedRecordImportSources()
	if !slices.Equal(supported, []string{importexportbiz.RecordImportSourceOnes}) {
		t.Fatalf("expected only [ones] source format, got %v", supported)
	}

	for _, raw := range []string{"", "ones", " ONES "} {
		src, err := resolveRecordImportSource(raw)
		if err != nil {
			t.Fatalf("resolveRecordImportSource(%q) failed: %v", raw, err)
		}
		if src.Name() != importexportbiz.RecordImportSourceOnes {
			t.Fatalf("resolveRecordImportSource(%q).Name() = %q, want %q", raw, src.Name(), importexportbiz.RecordImportSourceOnes)
		}
	}

	for _, raw := range []string{"jira", "feishu", "generic_csv", "linear"} {
		_, err := resolveRecordImportSource(raw)
		var domain *Error
		if !errors.As(err, &domain) || domain.Status != http.StatusBadRequest || domain.Code != "unsupported_import_source" {
			t.Fatalf("resolveRecordImportSource(%q) got err=%v, want 400 unsupported_import_source", raw, err)
		}
	}
}

func TestRecordImportOnesSourceAdapterRoundTrip(t *testing.T) {
	src, err := resolveRecordImportSource(importexportbiz.RecordImportSourceOnes)
	if err != nil {
		t.Fatalf("resolve ones source: %v", err)
	}
	schema := minimalImportSchema()
	csvBody := "__title,priority\n名称,优先级\n适配器标题,high\n"
	var rows [][]string
	mode, headerRows, cols, total, err := parseRecordImportStreamWithSource(t.Context(), src, schema, importexportbiz.RecordImportFormatCSV, strings.NewReader(csvBody), nil, func(_ int, cells []string) error {
		rows = append(rows, slices.Clone(cells))
		return nil
	})
	if err != nil {
		t.Fatalf("parseRecordImportStreamWithSource failed: %v", err)
	}
	if mode != "id" || headerRows != 2 || total != 1 || len(cols) != 2 || len(rows) != 1 {
		t.Fatalf("unexpected parse result: mode=%q headerRows=%d total=%d cols=%+v rows=%+v", mode, headerRows, total, cols, rows)
	}

	eval := src.EvaluateMappings(schema, cols)
	if len(eval) != 2 || eval[0].Target != importexportbiz.ImportColTitle || eval[0].Status != "matched" || eval[1].Target != "priority" || eval[1].Status != "matched" {
		t.Fatalf("unexpected evaluated mappings: %+v", eval)
	}

	parsed := src.ParseRow(schema, eval, recordImportMemberDirectory{}, 3, rows[0])
	if len(parsed.errors) != 0 || parsed.input.Title != "适配器标题" {
		t.Fatalf("unexpected parsed row: title=%q errs=%+v", parsed.input.Title, parsed.errors)
	}
}
