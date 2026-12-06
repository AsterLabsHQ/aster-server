package store

import (
	"encoding/json"
	"testing"
)

// TestImportableExportCellCompatibility exercises formatImportableExportCell in
// untouched record_import_schema.go while importexport lives in internal/store.
func TestImportableExportCellCompatibility(t *testing.T) {
	row := recordQueryRow{
		RecordQueryItem: RecordQueryItem{
			ID:          "rec-1",
			Title:       "=SUM(A1)",
			TypeID:      "task",
			Status:      "open",
			AssigneeIDs: []string{"m1", "m2"},
			Values: map[string]json.RawMessage{
				"f_tags": json.RawMessage(`["a","b"]`),
			},
		},
	}
	meta := recordExportMetadata{
		parentID:       "parent-1",
		scheduleStruct: &Schedule{StartDate: "2026-04-01", DueDate: "2026-04-05"},
		relations:      map[string][]string{importRelationPrefix + "rel1": {"peer-1", "peer-2"}},
	}
	if got := formatImportableExportCell(row, meta, Field{}, false, importColTitle, true); got != "'=SUM(A1)" {
		t.Fatalf("title cell = %q", got)
	}
	if got := formatImportableExportCell(row, meta, Field{}, false, importColSchedule, false); got != "2026-04-01 ~ 2026-04-05" {
		t.Fatalf("schedule cell = %q", got)
	}
	if got := formatImportableExportCell(row, meta, Field{Kind: "tags"}, true, "f_tags", false); got != "a|b" {
		t.Fatalf("tags cell = %q", got)
	}
	if got := formatImportableExportCell(row, meta, Field{}, false, importRelationPrefix+"rel1", false); got != "peer-1|peer-2" {
		t.Fatalf("relation cell = %q", got)
	}
}
