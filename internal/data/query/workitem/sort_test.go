package workitem

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

func TestRecordSortKeysAndCursor(t *testing.T) {
	keys := resolveRecordSortKeys([]workitemquery.RecordFieldSort{
		{FieldID: "due", Direction: "desc"}, {Property: "number", Direction: "asc"}, {FieldID: "score", Direction: "asc"},
	}, map[string]configengine.RecordFilterField{"due": {Kind: "date"}, "score": {Kind: "number"}}, []string{"bug"})
	plan := projectRecordQuery{sortKeys: keys}

	createdAt := time.Date(2026, 12, 23, 8, 0, 0, 123456000, time.UTC)
	row := recordQueryRow{RecordQueryItem: workitemquery.RecordQueryItem{ID: "019b0000-0000-7000-8000-000000000001", CreatedAt: createdAt}}
	row.sortValues = []recordSortValue{{Text: []byte("2026-12-31")}, {}, {Number: "-12.50"}}
	order := recordQueryOrder{sort: workitemquery.RecordQueryCreatedDesc}
	cursor, err := encodeRecordQueryCursor("scope", 3, "", nil, order, row)
	if err != nil {
		t.Fatal(err)
	}
	position, err := decodeRecordQueryCursor(cursor, "scope", 3, "", nil, order, keys...)
	if err != nil || !validRecordSortValues(position.Sort, keys) {
		t.Fatalf("cursor returned %+v, %v", position, err)
	}
	if _, err := decodeRecordQueryCursor(cursor, "scope", 3, "", nil, order); err == nil {
		t.Fatal("unsorted query accepted a field sort anchor")
	}
	raw, err := plan.encodeSortKeys(position)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got[0]["kind"] != "date" || got[0]["descending"] != true || got[0]["afterText"] != "2026-12-31" || got[0]["weight"] != 9.0 ||
		got[1]["kind"] != "record.number" || got[1]["fieldId"] != nil || got[1]["afterText"] != nil || got[1]["afterNumber"] != nil || got[1]["weight"] != 3.0 ||
		got[2]["typeId"] != "bug" || got[2]["afterNumber"] != "-12.50" || got[2]["weight"] != 1.0 {
		t.Fatalf("sort parameters are %s", raw)
	}
	for name, values := range map[string][]recordSortValue{
		"missing key":   {{}, {}},
		"numeric date":  {{Number: "123"}, {}, {}},
		"text number":   {{}, {Text: []byte("3")}, {}},
		"two values":    {{Number: "1", Text: []byte("a")}, {}, {}},
		"not a number":  {{}, {}, {Number: "1e9"}},
		"NUL character": {{Text: []byte("a\x00")}, {}, {}},
		"invalid UTF-8": {{Text: []byte{0xff}}, {}, {}},
	} {
		if validRecordSortValues(values, keys) {
			t.Errorf("%s was accepted", name)
		}
	}

	// The longest text keys must still fit into the accepted cursor length.
	directory := int64(1 << 62)
	revision := workitemquery.ProjectViewReadRevision(strings.Repeat("f", 64))
	longest := recordSortValue{Text: []byte(strings.Repeat("\U0010ffff", 128))}
	row.sortValues = []recordSortValue{longest, longest, longest}
	if cursor, err = encodeRecordQueryCursor("scope", 1<<62, revision, &directory, order, row); err != nil || len(cursor) > 4096 {
		t.Fatalf("longest cursor has %d characters, %v", len(cursor), err)
	}
}

func TestNormalizeRecordQueryFieldSorts(t *testing.T) {
	sorts := []workitemquery.RecordFieldSort{{Property: "title", Direction: "asc"}}
	input := workitemquery.RecordQueryInput{FieldSorts: sorts}
	if err := normalizeRecordQuery(&input); err != nil || input.Sort != "" {
		t.Fatalf("field sorting became %+v, %v", input, err)
	}
	for _, bad := range []workitemquery.RecordQueryInput{
		{FieldSorts: sorts, Sort: workitemquery.RecordQueryTitleAsc},
		{FieldSorts: sorts, FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "score", Direction: "asc"}},
	} {
		if err := normalizeRecordQuery(&bad); err == nil {
			t.Errorf("accepted two orderings: %+v", bad)
		}
	}
	for name, query := range map[string]workitemquery.RecordQueryInput{"sorting": {FieldSorts: sorts}, "total": {IncludeTotal: true}} {
		if err := normalizeCrossProjectRecordSourceQuery(&query); err == nil {
			t.Errorf("cross-project source accepted %s", name)
		}
	}
	if _, _, err := normalizeRecordExport(&workitemquery.RecordExportInput{Query: &workitemquery.RecordQueryInput{IncludeTotal: true}}); err == nil {
		t.Error("export accepted includeTotal")
	}
}
