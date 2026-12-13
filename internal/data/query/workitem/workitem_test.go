package workitem

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func TestNilServiceReturnsErrNilDB(t *testing.T) {
	ctx := context.Background()
	sub, err := authz.NewMemberSubject("tenant-1", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	caller := workitemquery.MemberCaller(sub)
	var svc *Service
	if _, err := svc.QueryRecords(ctx, caller, "proj-1", workitemquery.RecordQueryInput{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("QueryRecords nil svc err = %v, want ErrNilDB", err)
	}
	if _, err := svc.QueryRecordsAcrossProjects(ctx, caller, workitemquery.CrossProjectRecordQueryInput{
		Projects: []workitemquery.CrossRecordProjectQuery{{ProjectID: "proj-1"}},
	}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("QueryRecordsAcrossProjects nil svc err = %v, want ErrNilDB", err)
	}
	if _, err := svc.ExportRecords(ctx, caller, "proj-1", workitemquery.RecordExportInput{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("ExportRecords nil svc err = %v, want ErrNilDB", err)
	}
}

func TestNormalizeRecordQueryAndCursors(t *testing.T) {
	input := workitemquery.RecordQueryInput{}
	if err := normalizeRecordQuery(&input); err != nil {
		t.Fatalf("normalize default query: %v", err)
	}
	if input.Limit != 50 {
		t.Fatalf("default limit = %d, want 50", input.Limit)
	}

	// Reject combining Sort with FormulaSort.
	bad := workitemquery.RecordQueryInput{Sort: "title_asc", FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "f_double", Direction: "asc"}}
	if err := normalizeRecordQuery(&bad); err == nil {
		t.Fatal("expected error when combining sort and formulaSort")
	}

	// Reject combining LineIDs and RoutingKeys in BusinessLineFilter.
	badBL := workitemquery.RecordQueryInput{BusinessLineFilter: &workitemquery.BusinessLineFilter{LineIDs: []string{"bl-1"}, RoutingKeys: []string{"rk-1"}}}
	if err := normalizeRecordQuery(&badBL); err == nil {
		t.Fatal("expected error when combining lineIds and routingKeys")
	}

	// Cursor encode/decode round-trip + tamper + staleness checks.
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	dirRev := int64(3)
	scope := "scope-abc"
	order := recordQueryOrder{sort: workitemquery.RecordQueryCreatedDesc}
	row := recordQueryRow{RecordQueryItem: workitemquery.RecordQueryItem{ID: id.String(), CreatedAt: createdAt}}

	cursor, err := encodeRecordQueryCursor(scope, 7, "", &dirRev, order, row)
	if err != nil {
		t.Fatalf("encode cursor: %v", err)
	}
	pos, err := decodeRecordQueryCursor(cursor, scope, 7, "", &dirRev, order)
	if err != nil {
		t.Fatalf("decode valid cursor: %v", err)
	}
	if pos.ID != id.String() || !pos.At.Equal(createdAt) {
		t.Fatalf("decoded cursor mismatch: %+v", pos)
	}
	// Wrong scope -> 400 invalid_cursor.
	if _, err := decodeRecordQueryCursor(cursor, "other-scope", 7, "", &dirRev, order); httperr.MapHTTP(err).Code != "invalid_cursor" {
		t.Fatalf("wrong scope err = %v", err)
	}
	// Stale config revision -> 409 stale_query_cursor.
	if _, err := decodeRecordQueryCursor(cursor, scope, 8, "", &dirRev, order); httperr.MapHTTP(err).Code != "stale_query_cursor" {
		t.Fatalf("stale config err = %v", err)
	}
	// Stale business line directory revision -> 409 stale_query_cursor.
	nextDirRev := int64(4)
	if _, err := decodeRecordQueryCursor(cursor, scope, 7, "", &nextDirRev, order); httperr.MapHTTP(err).Code != "stale_query_cursor" {
		t.Fatalf("stale directory err = %v", err)
	}
}

func TestExtractFlatAndLeaves(t *testing.T) {
	fields := map[string]configengine.RecordFilterField{
		"f_num":  {Kind: "number"},
		"f_text": {Kind: "text"},
	}
	flatFilter := workitemquery.RecordQueryFilter{
		All: []workitemquery.RecordQueryFilter{
			{FieldID: "f_num", Operator: "gte", Value: json.RawMessage("10")},
			{FieldID: "f_text", Operator: "contains", Value: json.RawMessage(`"hello"`)},
		},
	}
	nodes, err := configengine.CompileRecordFilter(flatFilter, fields, configengine.RecordFilterNative)
	if err != nil {
		t.Fatalf("compile flat filter: %v", err)
	}
	leaves, flat := extractFlatAndLeaves(nodes)
	if !flat || len(leaves) != 2 {
		t.Fatalf("expected flat AND with 2 leaves, got flat=%v len=%d", flat, len(leaves))
	}

	orFilter := workitemquery.RecordQueryFilter{
		Any: []workitemquery.RecordQueryFilter{
			{FieldID: "f_num", Operator: "eq", Value: json.RawMessage("1")},
			{FieldID: "f_num", Operator: "eq", Value: json.RawMessage("2")},
		},
	}
	orNodes, err := configengine.CompileRecordFilter(orFilter, fields, configengine.RecordFilterNative)
	if err != nil {
		t.Fatalf("compile OR filter: %v", err)
	}
	if _, isFlat := extractFlatAndLeaves(orNodes); isFlat {
		t.Fatal("OR filter must not be treated as flat AND")
	}
}

func TestPortableFilterOperandPreservesTagLimit(t *testing.T) {
	tags := make([]string, 21)
	for i := range tags {
		tags[i] = strconv.Itoa(i)
	}
	for _, size := range []int{20, 21} {
		raw, err := json.Marshal(tags[:size])
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = portableFilterOperand(workitemquery.PortableFilter{FieldKind: "tags", Operator: "eq", Value: raw})
		if (err == nil) != (size == 20) {
			t.Fatalf("portable filter with %d tags: %v", size, err)
		}
	}
}

func TestFormulaEvaluationAndExportFormatting(t *testing.T) {
	fields := []fieldDef{
		{ID: "price", Kind: "number"},
		{ID: "qty", Kind: "number"},
		{
			ID:   "total",
			Kind: "formula",
			Formula: &formulaDefinition{
				ResultKind: "number",
				Expression: formulaExpression{
					Op: "multiply",
					Args: []formulaExpression{
						{Op: "field", FieldID: "price"},
						{Op: "field", FieldID: "qty"},
					},
				},
			},
		},
	}
	values := map[string]json.RawMessage{
		"price": json.RawMessage("12.5"),
		"qty":   json.RawMessage("4"),
	}
	out := evaluateFormulaFieldsWithRollups(fields, values, func(string) bool { return true }, nil)
	if got := string(out["total"]); got != `"50"` {
		t.Fatalf("formula total = %s, want %q", got, `"50"`)
	}

	// Hidden operand suppresses formula output.
	hiddenOut := evaluateFormulaFieldsWithRollups(fields, values, func(id string) bool { return id != "price" }, nil)
	if _, exists := hiddenOut["total"]; exists {
		t.Fatalf("formula with hidden operand must not emit value: %v", hiddenOut)
	}

	// CSV formula injection escaping.
	for _, risky := range []string{"=SUM(A1)", "+cmd", "-1+1", "@calc", "\t123", "＝1"} {
		escaped := safeRecordCSVText(risky)
		if !strings.HasPrefix(escaped, "'") {
			t.Fatalf("safeRecordCSVText(%q) = %q, expected leading apostrophe", risky, escaped)
		}
	}
	if got := safeRecordCSVText("normal text"); got != "normal text" {
		t.Fatalf("safeRecordCSVText altered safe text: %q", got)
	}

	// Importable schedule formatting.
	if got := formatImportableSchedule(&exportSchedule{StartDate: "2026-04-01", DueDate: "2026-04-10"}); got != "2026-04-01 ~ 2026-04-10" {
		t.Fatalf("schedule format = %q", got)
	}

	// Numeric comparison order.
	a := crossProjectRecordSortCandidate{value: strPtr("2"), number: big.NewRat(2, 1)}
	b := crossProjectRecordSortCandidate{value: strPtr("10"), number: big.NewRat(10, 1)}
	if compareCrossProjectSortValues(a, b, false) >= 0 {
		t.Fatal("expected 2 < 10 in ascending numeric sort")
	}
	if compareCrossProjectSortValues(a, b, true) <= 0 {
		t.Fatal("expected 2 after 10 in descending numeric sort")
	}
}

func strPtr(s string) *string { return &s }
