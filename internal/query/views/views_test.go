package views

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

func TestRevisionValidators(t *testing.T) {
	valid := strings.Repeat("0a", 32)
	if !ValidProjectViewSettingsRevision(ProjectViewSettingsRevision(valid)) {
		t.Fatal("rejected valid settings revision")
	}
	if !ValidProjectViewReadRevision(ProjectViewReadRevision(valid)) {
		t.Fatal("rejected valid read revision")
	}
	if !WorkItemRevision(valid).Valid() {
		t.Fatal("rejected valid work item revision")
	}
	for _, bad := range []string{"", strings.Repeat("A", 64), strings.Repeat("a", 63), strings.Repeat("g", 64)} {
		if ValidProjectViewSettingsRevision(ProjectViewSettingsRevision(bad)) ||
			ValidProjectViewReadRevision(ProjectViewReadRevision(bad)) ||
			WorkItemRevision(bad).Valid() {
			t.Fatalf("accepted invalid revision %q", bad)
		}
	}
}

func TestCursorRoundTripAndStaleness(t *testing.T) {
	const (
		scope     = "scope-digest-1"
		recordID  = "019573f3-3a72-7c90-8000-000000000001"
		viewRev   = ProjectViewReadRevision("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		otherView = ProjectViewReadRevision("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	)
	createdAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	dirRev := int64(3)
	order := recordQueryOrder{sort: recordQueryCreatedDesc, title: false}

	cursor, err := encodeRecordQueryCursor(scope, 5, viewRev, &dirRev, order, recordID, createdAt, "")
	if err != nil {
		t.Fatalf("encode cursor: %v", err)
	}
	pos, err := decodeRecordQueryCursor(cursor, scope, 5, viewRev, &dirRev, order)
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if pos.ID != recordID || pos.At == nil || !pos.At.Equal(createdAt) {
		t.Fatalf("decoded mismatch: %+v", pos)
	}

	// Config revision drift => 409 stale_query_cursor
	_, err = decodeRecordQueryCursor(cursor, scope, 6, viewRev, &dirRev, order)
	assertErrCode(t, err, http.StatusConflict, "stale_query_cursor")

	// View revision drift => 409 stale_query_cursor
	_, err = decodeRecordQueryCursor(cursor, scope, 5, otherView, &dirRev, order)
	assertErrCode(t, err, http.StatusConflict, "stale_query_cursor")

	// Business line directory revision drift => 409 stale_query_cursor
	nextDir := int64(4)
	_, err = decodeRecordQueryCursor(cursor, scope, 5, viewRev, &nextDir, order)
	assertErrCode(t, err, http.StatusConflict, "stale_query_cursor")

	// Different scope / wrong sort order / missing directory revision => 400 invalid_cursor
	_, err = decodeRecordQueryCursor(cursor, "other-scope", 5, viewRev, &dirRev, order)
	assertErrCode(t, err, http.StatusBadRequest, "invalid_cursor")

	_, err = decodeRecordQueryCursor(cursor, scope, 5, viewRev, &dirRev, recordQueryOrder{sort: recordQueryTitleAsc, title: true})
	assertErrCode(t, err, http.StatusBadRequest, "invalid_cursor")

	_, err = decodeRecordQueryCursor(cursor, scope, 5, viewRev, nil, order)
	assertErrCode(t, err, http.StatusBadRequest, "invalid_cursor")
}

func TestNormalizeTreeQueryBounds(t *testing.T) {
	q := TreeQuery{}
	if err := normalizeTreeQuery(&q, 3); err != nil {
		t.Fatalf("default query failed: %v", err)
	}
	if q.Limit != 50 || q.ExpandDepth != 1 {
		t.Fatalf("unexpected defaults: %+v", q)
	}

	badParent := TreeQuery{ParentID: "019573f3-3a72-7c90-8000-000000000001", ParentLevel: 3}
	assertErrCode(t, normalizeTreeQuery(&badParent, 3), http.StatusBadRequest, "invalid_tree_parent")

	badDepth := TreeQuery{ExpandDepth: 11}
	assertErrCode(t, normalizeTreeQuery(&badDepth, 3), http.StatusBadRequest, "invalid_tree_expand_depth")

	badSearch := TreeQuery{Search: strings.Repeat("x", 201)}
	assertErrCode(t, normalizeTreeQuery(&badSearch, 3), http.StatusBadRequest, "invalid_record_query")
}

func TestCompileFilterNodeASTAndModes(t *testing.T) {
	fields := map[string]recordFilterField{
		"score":   {kind: "number", formula: true},
		"status":  {kind: "select", options: []string{"open", "done"}},
		"comment": {kind: "text"},
	}
	rawFilter := &RecordQueryFilter{
		All: []RecordQueryFilter{
			{FieldID: "status", Operator: "eq", Value: json.RawMessage(`"open"`)},
			{Any: []RecordQueryFilter{
				{FieldID: "score", Operator: "gt", Value: json.RawMessage(`10`)},
				{FieldID: "comment", Operator: "contains", Value: json.RawMessage(`"urgent"`)},
			}},
		},
	}
	normalized, err := normalizeRecordQueryFilter(rawFilter)
	if err != nil {
		t.Fatalf("normalize filter: %v", err)
	}

	// Native mode rejects formula field
	if _, err := compileFilterNode(*normalized, fields, filterModeNative); err == nil {
		t.Fatal("expected native mode to reject formula field")
	}

	// Candidate mode replaces formula leaf with "true"
	cand, err := compileFilterNode(*normalized, fields, filterModeCandidate)
	if err != nil {
		t.Fatalf("candidate compile: %v", err)
	}
	if len(cand) != 5 || cand[0].Op != "all" || cand[2].Op != "any" || cand[3].Op != "true" || cand[4].Op != "leaf" {
		t.Fatalf("unexpected candidate AST: %+v", cand)
	}

	// Computed mode keeps formula leaf marked Formula: true
	comp, err := compileFilterNode(*normalized, fields, filterModeComputed)
	if err != nil {
		t.Fatalf("computed compile: %v", err)
	}
	if len(comp) != 5 || !comp[3].Formula || comp[3].Op != "leaf" || comp[3].FieldID != "score" {
		t.Fatalf("unexpected computed AST: %+v", comp)
	}
}

func TestEvaluateFormulaFieldsRespectsFieldReadability(t *testing.T) {
	fields := []fieldDef{
		{ID: "price", Kind: "number"},
		{ID: "qty", Kind: "number"},
		{
			ID:   "total",
			Kind: formulaFieldKind,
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
		"price": json.RawMessage(`12.5`),
		"qty":   json.RawMessage(`4`),
	}
	// Readable when all dependencies are readable
	full := evaluateFormulaFieldsWithRollups(fields, values, func(string) bool { return true }, nil)
	if string(full["total"]) != `"50"` {
		t.Fatalf("unexpected full formula result: %s", full["total"])
	}
	// Redacted when any dependency is unreadable
	redacted := evaluateFormulaFieldsWithRollups(fields, values, func(id string) bool { return id != "price" }, nil)
	if _, ok := redacted["total"]; ok {
		t.Fatalf("formula leaked protected dependency: %+v", redacted)
	}
}

func TestNilDBRejected(t *testing.T) {
	member, err := authz.NewMemberSubject("t1", "m1")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(nil)
	if _, err := svc.Views(context.Background(), member, "p1"); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("expected ErrNilDB from Views, got %v", err)
	}
	if _, err := svc.View(context.Background(), member, "p1", "v1"); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("expected ErrNilDB from View, got %v", err)
	}
	if _, err := svc.QueryProjectViewTree(context.Background(), MemberCaller(member), "p1", "v1", TreeQuery{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("expected ErrNilDB from QueryProjectViewTree, got %v", err)
	}
}

func assertErrCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d %s, got nil", status, code)
	}
	mapped := errs.MapHTTP(err)
	if mapped.Status != status || mapped.Code != code {
		t.Fatalf("expected %d %s, got %d %s (%v)", status, code, mapped.Status, mapped.Code, err)
	}
}
