package workitem

import (
	"encoding/json"
	"slices"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

func TestExportCodeFieldPrecedesDisplayCode(t *testing.T) {
	input := workitemquery.RecordExportInput{Importable: true, Columns: []string{"__id", "__code", "__title"}}
	query, _, err := normalizeRecordExport(&input)
	if err != nil || query.FieldIDs == nil || !slices.Equal(*query.FieldIDs, []string{"__code"}) {
		t.Fatalf("field projection = %+v, err=%v", query.FieldIDs, err)
	}
	row := recordQueryRow{RecordQueryItem: workitemquery.RecordQueryItem{
		Values: map[string]json.RawMessage{"__code": json.RawMessage(`"BUG-2"`)},
	}}
	meta := recordExportMetadata{displayCode: "BUG-1"}
	field := fieldDef{ID: "__code", Kind: "text"}
	for _, render := range []func(recordQueryRow, recordExportMetadata, fieldDef, bool, string, bool) string{
		recordExportCell, formatImportableExportCell,
	} {
		if got := render(row, meta, field, true, "__code", true); got != "BUG-2" {
			t.Fatalf("custom code = %q", got)
		}
		if got := render(recordQueryRow{}, meta, field, true, "__code", true); got != "" {
			t.Fatalf("redacted code = %q", got)
		}
		if got := render(row, meta, fieldDef{}, false, "__code", true); got != "BUG-1" {
			t.Fatalf("display code = %q", got)
		}
	}
}
