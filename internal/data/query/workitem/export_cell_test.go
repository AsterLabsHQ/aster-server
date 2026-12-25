package workitem

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

func TestImportableExportCellFormat(t *testing.T) {
	row := recordQueryRow{
		RecordQueryItem: workitemquery.RecordQueryItem{
			ID:          "rec-1",
			DisplayCode: "TASK-1",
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
		displayCode:    "TASK-9",
		parentID:       "parent-1",
		scheduleStruct: &exportSchedule{StartDate: "2026-04-01", DueDate: "2026-04-05"},
		relations:      map[string][]string{workitemquery.RelationColPrefix + "rel1": {"peer-1", "peer-2"}},
	}
	if got := recordExportCell(row, meta, fieldDef{}, false, workitemquery.ColCode, false); got != "TASK-9" {
		t.Fatalf("standard code cell with meta = %q, want TASK-9", got)
	}
	if got := formatImportableExportCell(row, meta, fieldDef{}, false, workitemquery.ColCode, false); got != "TASK-9" {
		t.Fatalf("importable code cell with meta = %q, want TASK-9", got)
	}
	if got := formatImportableExportCell(row, recordExportMetadata{}, fieldDef{}, false, workitemquery.ColCode, false); got != "TASK-1" {
		t.Fatalf("importable code cell fallback = %q, want TASK-1", got)
	}
	if got := formatImportableExportCell(row, meta, fieldDef{}, false, workitemquery.ColTitle, true); got != "'=SUM(A1)" {
		t.Fatalf("title cell = %q", got)
	}
	if got := formatImportableExportCell(row, meta, fieldDef{}, false, workitemquery.ColSchedule, false); got != "2026-04-01 ~ 2026-04-05" {
		t.Fatalf("schedule cell = %q", got)
	}
	if got := formatImportableExportCell(row, meta, fieldDef{Kind: "tags"}, true, "f_tags", false); got != "a|b" {
		t.Fatalf("tags cell = %q", got)
	}
	if got := formatImportableExportCell(row, meta, fieldDef{}, false, workitemquery.RelationColPrefix+"rel1", false); got != "peer-1|peer-2" {
		t.Fatalf("relation cell = %q", got)
	}

	// Omitted columns on importable export include __id and __code for update round-trips.
	imp := workitemquery.RecordExportInput{Importable: true}
	if _, _, err := normalizeRecordExport(&imp); err != nil {
		t.Fatalf("normalizeRecordExport importable: %v", err)
	}
	if len(imp.Columns) != 3 || imp.Columns[0] != workitemquery.ColID || imp.Columns[1] != workitemquery.ColCode || imp.Columns[2] != workitemquery.ColTitle {
		t.Fatalf("unexpected default importable columns: %v", imp.Columns)
	}
	plain := workitemquery.RecordExportInput{}
	if _, _, err := normalizeRecordExport(&plain); err != nil {
		t.Fatalf("normalizeRecordExport plain: %v", err)
	}
	if len(plain.Columns) != 1 || plain.Columns[0] != workitemquery.ColTitle {
		t.Fatalf("unexpected default plain columns: %v", plain.Columns)
	}
}

func TestCascadingOptionExportCellFormat(t *testing.T) {
	options := []configmodel.Option{
		{ID: "flat", Label: "平级"},
		{ID: "root", Label: "硬件"},
		{ID: "mid", Label: "主板", ParentID: "root"},
		{ID: "leaf", Label: "电源", ParentID: "mid"},
		{ID: "leaf2", Label: "内存", ParentID: "mid"},
	}
	paths := configmodel.OptionPaths(options)
	importablePaths := importableOptionPaths(options, paths)
	singleField := fieldDef{Kind: "select", Options: options, OptionPaths: paths, ImportableOptionPaths: importablePaths}
	multiField := fieldDef{Kind: "multi_select", Options: options, OptionPaths: paths, ImportableOptionPaths: importablePaths}
	row := recordQueryRow{
		RecordQueryItem: workitemquery.RecordQueryItem{
			ID: "rec-1", TypeID: "task",
			Values: map[string]json.RawMessage{
				"cat_flat": json.RawMessage(`"flat"`),
				"cat_deep": json.RawMessage(`"leaf"`),
				"cats":     json.RawMessage(`["flat","leaf","leaf2"]`),
			},
		},
	}
	meta := recordExportMetadata{}

	// Flat option without a parent keeps its stored ID as before.
	if got := recordExportCell(row, meta, singleField, true, "cat_flat", false); got != "flat" {
		t.Fatalf("standard flat export = %q, want flat", got)
	}
	if got := formatImportableExportCell(row, meta, singleField, true, "cat_flat", false); got != "flat" {
		t.Fatalf("importable flat export = %q, want flat", got)
	}
	// Parented option exports its full "Parent / Child" path in both standard and importable formats.
	if got := recordExportCell(row, meta, singleField, true, "cat_deep", false); got != "硬件 / 主板 / 电源" {
		t.Fatalf("standard cascading export = %q", got)
	}
	if got := formatImportableExportCell(row, meta, singleField, true, "cat_deep", false); got != "硬件 / 主板 / 电源" {
		t.Fatalf("importable cascading export = %q", got)
	}
	if got := recordExportCell(row, meta, multiField, true, "cats", false); got != `["flat","硬件 / 主板 / 电源","硬件 / 主板 / 内存"]` {
		t.Fatalf("standard multi cascading export = %q", got)
	}
	if got := formatImportableExportCell(row, meta, multiField, true, "cats", false); got != "flat|硬件 / 主板 / 电源|硬件 / 主板 / 内存" {
		t.Fatalf("importable multi cascading export = %q", got)
	}

	// Colliding " / " label forces importable export to fall back to option ID for lossless round trip.
	clashOptions := []configmodel.Option{
		{ID: "flat_ab", Label: "A / B"},
		{ID: "p_a", Label: "A"},
		{ID: "c_b", Label: "B", ParentID: "p_a"},
		{ID: "c_pipe", Label: "X|Y", ParentID: "p_a"},
	}
	clashPaths := configmodel.OptionPaths(clashOptions)
	clashImportable := importableOptionPaths(clashOptions, clashPaths)
	clashSingle := fieldDef{Kind: "select", Options: clashOptions, OptionPaths: clashPaths, ImportableOptionPaths: clashImportable}
	clashMulti := fieldDef{Kind: "multi_select", Options: clashOptions, OptionPaths: clashPaths, ImportableOptionPaths: clashImportable}
	clashRow := recordQueryRow{
		RecordQueryItem: workitemquery.RecordQueryItem{
			ID: "rec-2", TypeID: "task",
			Values: map[string]json.RawMessage{
				"single": json.RawMessage(`"c_b"`),
				"multi":  json.RawMessage(`["c_b","c_pipe"]`),
			},
		},
	}
	if got := recordExportCell(clashRow, meta, clashSingle, true, "single", false); got != "A / B" {
		t.Fatalf("standard export should still emit path, got %q", got)
	}
	if got := formatImportableExportCell(clashRow, meta, clashSingle, true, "single", false); got != "c_b" {
		t.Fatalf("importable colliding select export = %q, want c_b", got)
	}
	if got := formatImportableExportCell(clashRow, meta, clashMulti, true, "multi", false); got != "c_b|c_pipe" {
		t.Fatalf("importable colliding/pipe multi export = %q, want c_b|c_pipe", got)
	}
}
