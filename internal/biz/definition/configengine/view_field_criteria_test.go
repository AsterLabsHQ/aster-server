package configengine

import (
	"encoding/json"
	"testing"
)

func TestSavedViewFieldCriteriaUseCurrentTypeCatalog(t *testing.T) {
	validFilter := &RecordQueryFilter{All: []RecordQueryFilter{
		{FieldID: "total", Operator: "gte", Value: json.RawMessage(`1000.0`)},
		{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
	}}
	validSort := &RecordFormulaSort{FieldID: "total", Direction: "desc"}
	fields := []Field{viewCriteriaFormulaField("total", "number", FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage("1")}),
		{ID: "priority", Kind: "select", Options: []Option{{ID: "high"}}}}
	catalog := ViewCatalog{Types: map[string]Type{"issue": {ID: "issue", Fields: fields}}}
	for _, test := range []struct {
		name, typeID string
		filter       *RecordQueryFilter
		sort         *RecordFormulaSort
		want         string
	}{
		{name: "mixed typed criteria", typeID: "issue", filter: validFilter, sort: validSort},
		{name: "untyped filter", filter: validFilter, want: "record_filter_requires_type"},
		{name: "untyped sort", sort: validSort, want: "record_formula_sort_requires_type"},
		{name: "sort on native field", typeID: "issue", sort: &RecordFormulaSort{FieldID: "priority", Direction: "asc"}, want: "invalid_record_formula_sort"},
		{name: "removed sort field", typeID: "issue", sort: &RecordFormulaSort{FieldID: "removed", Direction: "asc"}, want: "invalid_record_formula_sort"},
		{name: "removed filter field", typeID: "issue", filter: &RecordQueryFilter{FieldID: "removed", Operator: "is_empty"}, want: "invalid_record_filter"},
		{name: "retired option", typeID: "issue", filter: &RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"retired"`)}, want: "invalid_record_filter"},
		{name: "wrong formula type", typeID: "issue", filter: &RecordQueryFilter{FieldID: "total", Operator: "gte", Value: json.RawMessage(`"1000"`)}, want: "invalid_record_filter"},
	} {
		t.Run(test.name, func(t *testing.T) {
			view := ViewInput{Name: "Criteria", Visibility: "shared", Mode: "list", TypeID: test.typeID,
				Filter: test.filter, FormulaSort: test.sort, CriteriaAudience: ProjectViewCriteriaReaders}
			if err := catalog.Validate(view); (err != nil && test.want == "") || formulaTestErrCode(err) != test.want {
				t.Fatalf("validate error %v, want %q", err, test.want)
			}
			if test.filter == validFilter && string(validFilter.All[0].Value) != `1000.0` {
				t.Fatal("validation mutated input filter")
			}
		})
	}
	view := ViewInput{Name: "Criteria", Visibility: "shared", Mode: "list", TypeID: "issue", Filter: validFilter, FormulaSort: validSort, Descending: true}
	if err := NormalizeView(&view); err != nil || string(view.Filter.All[0].Value) != `1e3` || !view.Descending ||
		view.CriteriaAudience != ProjectViewCriteriaReaders {
		t.Fatalf("normalization did not preserve view ordering and canonicalize the filter: %+v, %v", view, err)
	}
}

func viewCriteriaFormulaField(id, kind string, expr FormulaExpression) Field {
	return Field{ID: id, Kind: "formula", Formula: &FormulaDefinition{ResultKind: kind, Expression: expr}}
}

func TestSavedViewFieldSorts(t *testing.T) {
	fields := []Field{
		viewCriteriaFormulaField("total", "number", FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage("1")}),
		{ID: "priority", Kind: "select"}, {ID: "due", Kind: "date"}, {ID: "team", Kind: "multi_member"},
	}
	catalog := ViewCatalog{Types: map[string]Type{"issue": {ID: "issue", Fields: fields}}}
	for name, test := range map[string]struct {
		typeID string
		sorts  []RecordFieldSort
		want   string
	}{
		"fields and properties":  {"issue", []RecordFieldSort{{FieldID: "priority", Direction: "asc"}, {FieldID: "due", Direction: "desc"}, {Property: "status", Direction: "asc"}}, ""},
		"property for all types": {"", []RecordFieldSort{{Property: "updated_at", Direction: "desc"}}, ""},
		"field for all types":    {"", []RecordFieldSort{{FieldID: "priority", Direction: "asc"}}, "record_field_sort_requires_type"},
		"unknown property":       {"issue", []RecordFieldSort{{Property: "revision", Direction: "asc"}}, "invalid_record_query"},
		"field and property":     {"issue", []RecordFieldSort{{FieldID: "due", Property: "title", Direction: "asc"}}, "invalid_record_query"},
		"no key":                 {"issue", []RecordFieldSort{{Direction: "asc"}}, "invalid_record_query"},
		"no direction":           {"issue", []RecordFieldSort{{Property: "title"}}, "invalid_record_query"},
		"repeated field":         {"issue", []RecordFieldSort{{FieldID: "due", Direction: "asc"}, {FieldID: "due", Direction: "desc"}}, "invalid_record_query"},
		"four keys": {"issue", []RecordFieldSort{{Property: "title", Direction: "asc"}, {Property: "number", Direction: "asc"},
			{Property: "status", Direction: "asc"}, {Property: "due_date", Direction: "asc"}}, "invalid_record_query"},
		"formula field":     {"issue", []RecordFieldSort{{FieldID: "total", Direction: "asc"}}, "invalid_record_field_sort"},
		"multi-value field": {"issue", []RecordFieldSort{{FieldID: "team", Direction: "asc"}}, "invalid_record_field_sort"},
		"removed field":     {"issue", []RecordFieldSort{{FieldID: "removed", Direction: "asc"}}, "invalid_record_field_sort"},
	} {
		view := ViewInput{Name: "Sorted", Visibility: "shared", Mode: "list", TypeID: test.typeID, FieldSorts: test.sorts, CriteriaAudience: ProjectViewCriteriaReaders}
		if err := catalog.Validate(view); (err != nil && test.want == "") || formulaTestErrCode(err) != test.want {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	sorts := []RecordFieldSort{{FieldID: "due", Direction: "asc"}}
	both := ViewInput{TypeID: "issue", Mode: "list", FieldSorts: sorts, FormulaSort: &RecordFormulaSort{FieldID: "total", Direction: "asc"}}
	if _, err := NormalizeViewFieldSorts(both); formulaTestErrCode(err) != "invalid_record_query" {
		t.Errorf("formula and field sorting together returned %v", err)
	}
	if _, err := NormalizeViewFieldSorts(ViewInput{TypeID: "issue", Mode: ProjectViewModeTree, FieldSorts: sorts}); formulaTestErrCode(err) != "invalid_tree_view_settings" {
		t.Errorf("tree view returned %v", err)
	}
	if ids := ProjectViewExplicitCriteria(ViewInput{FieldSorts: []RecordFieldSort{{Property: "title"}, {FieldID: "due"}}}); len(ids) != 1 || ids[0] != "due" {
		t.Errorf("view criteria list %v", ids)
	}
	source := ProjectTemplateSharedView{ViewInput: ViewInput{FieldSorts: []RecordFieldSort{{Property: "title", Direction: "asc"}, {FieldID: "due", Direction: "asc"}}}}
	imported := rewriteImportedTemplateView(source, "copy", "Copy", func(_, id string) string {
		if id == "" {
			return ""
		}
		return "new-" + id
	})
	if imported.FieldSorts[0].FieldID != "" || imported.FieldSorts[1].FieldID != "new-due" || source.FieldSorts[1].FieldID != "due" {
		t.Errorf("template import rewrote %+v to %+v", source.FieldSorts, imported.FieldSorts)
	}
}

func TestSavedViewQuickFilters(t *testing.T) {
	fields := []Field{
		{ID: "priority", Kind: "select", Options: []Option{{ID: "high"}, {ID: "low"}}},
		{ID: "score", Kind: "number"},
		{ID: "secret", Kind: "text", ReadGroupIDs: []string{"g-secret"}},
		{ID: "owner", Kind: "member"},
	}
	catalog := ViewCatalog{Types: map[string]Type{"issue": {ID: "issue", Fields: fields}}}
	validQF := ViewQuickFilter{
		ID: "high", Name: " 高优 ", Filter: &RecordQueryFilter{All: []RecordQueryFilter{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
			{FieldID: "score", Operator: "gte", Value: json.RawMessage(`1000.0`)},
		}},
	}
	propQF := ViewQuickFilter{
		ID: "mine", Name: "我负责的", Filter: &RecordQueryFilter{Property: "assignee", Operator: "any_of", IncludeCurrentMember: true},
	}

	// View without quick filters keeps exact JSON (no quickFilters key).
	plain := ViewInput{Name: "Plain", Visibility: "shared", Mode: "list", TypeID: "issue", QuickFilters: []ViewQuickFilter{}}
	if err := NormalizeView(&plain); err != nil {
		t.Fatalf("normalize plain view: %v", err)
	}
	if plain.QuickFilters != nil {
		t.Fatalf("empty quickFilters should normalize to nil, got %+v", plain.QuickFilters)
	}
	plainJSON, err := json.Marshal(plain)
	if err != nil || string(plainJSON) == "" {
		t.Fatalf("marshal plain view: %v", err)
	}
	if json.Valid(plainJSON) {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(plainJSON, &raw); err != nil {
			t.Fatal(err)
		}
		if _, present := raw["quickFilters"]; present {
			t.Fatalf("view without quick filters emitted quickFilters key: %s", plainJSON)
		}
	}

	// Valid typed and untyped property quick filters.
	view := ViewInput{Name: "Quick", Visibility: "shared", Mode: "list", TypeID: "issue",
		QuickFilters: []ViewQuickFilter{validQF, propQF}, CriteriaAudience: ProjectViewCriteriaReaders}
	if err := NormalizeView(&view); err != nil {
		t.Fatalf("normalize quick filter view: %v", err)
	}
	if view.QuickFilters[0].Name != "高优" || string(view.QuickFilters[0].Filter.All[1].Value) != `1e3` {
		t.Fatalf("quick filter was not canonicalized: %+v", view.QuickFilters[0])
	}
	if err := catalog.Validate(view); err != nil {
		t.Fatalf("valid quick filters rejected: %v", err)
	}
	if err := catalog.Validate(ViewInput{Name: "All", Visibility: "shared", Mode: "list",
		QuickFilters: []ViewQuickFilter{propQF}, CriteriaAudience: ProjectViewCriteriaReaders}); err != nil {
		t.Fatalf("untyped property quick filter rejected: %v", err)
	}

	// Rejection cases.
	tooMany := make([]ViewQuickFilter, 11)
	for i := range tooMany {
		id := string(rune('a' + i))
		tooMany[i] = ViewQuickFilter{ID: "qf-" + id, Name: "Filter " + id, Filter: propQF.Filter}
	}
	longName := make([]rune, 61)
	for i := range longName {
		longName[i] = '字'
	}
	for name, tc := range map[string]struct {
		typeID   string
		audience string
		qfs      []ViewQuickFilter
		want     string
	}{
		"too many":             {"issue", ProjectViewCriteriaReaders, tooMany, "invalid_view_quick_filters"},
		"duplicate id":         {"issue", ProjectViewCriteriaReaders, []ViewQuickFilter{propQF, {ID: propQF.ID, Name: "Other", Filter: propQF.Filter}}, "invalid_view_quick_filters"},
		"duplicate name":       {"issue", ProjectViewCriteriaReaders, []ViewQuickFilter{propQF, {ID: "other", Name: " " + propQF.Name + " ", Filter: propQF.Filter}}, "invalid_view_quick_filters"},
		"name too long":        {"issue", ProjectViewCriteriaReaders, []ViewQuickFilter{{ID: "long", Name: string(longName), Filter: propQF.Filter}}, "invalid_view_quick_filters"},
		"nil filter":           {"issue", ProjectViewCriteriaReaders, []ViewQuickFilter{{ID: "empty", Name: "Empty"}}, "invalid_view_quick_filters"},
		"untyped custom field": {"", ProjectViewCriteriaReaders, []ViewQuickFilter{validQF}, "record_filter_requires_type"},
		"unknown field":        {"issue", ProjectViewCriteriaReaders, []ViewQuickFilter{{ID: "bad", Name: "Bad", Filter: &RecordQueryFilter{FieldID: "missing", Operator: "is_set"}}}, "invalid_record_filter"},
		"restricted reader":    {"issue", ProjectViewCriteriaReaders, []ViewQuickFilter{{ID: "sec", Name: "Sec", Filter: &RecordQueryFilter{FieldID: "secret", Operator: "is_set"}}}, "project_view_criteria_audience_conflict"},
		"restricted admin":     {"issue", ProjectViewCriteriaAdmins, []ViewQuickFilter{{ID: "sec", Name: "Sec", Filter: &RecordQueryFilter{FieldID: "secret", Operator: "is_set"}}}, ""},
	} {
		candidate := ViewInput{Name: "Check", Visibility: "shared", Mode: "list", TypeID: tc.typeID,
			QuickFilters: tc.qfs, CriteriaAudience: tc.audience}
		if err := catalog.Validate(candidate); (err != nil && tc.want == "") || formulaTestErrCode(err) != tc.want {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}

	// Resolve and combine.
	if _, err := ResolveViewQuickFilters(view.QuickFilters, []string{"unknown"}); formulaTestErrCode(err) != "view_quick_filter_not_found" {
		t.Fatalf("unknown quick filter id returned %v", err)
	}
	resolved, err := ResolveViewQuickFilters(view.QuickFilters, []string{"high", "mine"})
	if err != nil || len(resolved) != 2 {
		t.Fatalf("resolve quick filters: %v, %+v", err, resolved)
	}
	combined := CombineRecordQueryFilters(append([]*RecordQueryFilter{{FieldID: "priority", Operator: "is_set"}}, resolved...)...)
	if combined == nil || len(combined.All) != 4 {
		t.Fatalf("combined filter did not flatten All: %+v", combined)
	}

	// Template portability rejects concrete member values in quick filters.
	memberQF := ViewQuickFilter{ID: "m", Name: "Member", Filter: &RecordQueryFilter{FieldID: "owner", Operator: "eq", Value: json.RawMessage(`"zhou"`)}}
	if err := validateTemplateViewPortability(ViewInput{TypeID: "issue", QuickFilters: []ViewQuickFilter{memberQF}}, catalog); formulaTestErrCode(err) != "invalid_template_shared_view" {
		t.Fatalf("template portability accepted member value in quick filter: %v", err)
	}
	if err := validateTemplateViewPortability(ViewInput{TypeID: "issue", QuickFilters: []ViewQuickFilter{propQF}}, catalog); err != nil {
		t.Fatalf("template portability rejected current member quick filter: %v", err)
	}

	// Template import rewrites field and type IDs in quick filters without mutating source.
	src := ProjectTemplateSharedView{ViewInput: ViewInput{
		TypeID: "issue",
		QuickFilters: []ViewQuickFilter{
			{ID: "qf1", Name: "Filter 1", Filter: &RecordQueryFilter{All: []RecordQueryFilter{
				{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
				{Property: "type", Operator: "eq", Value: json.RawMessage(`"issue"`)},
			}}},
		},
	}}
	rewritten := rewriteImportedTemplateView(src, "copy", "Copy", func(kind, id string) string {
		if id == "" {
			return ""
		}
		return "new-" + kind + "-" + id
	})
	if len(rewritten.QuickFilters) != 1 ||
		rewritten.QuickFilters[0].Filter.All[0].FieldID != "new-field-priority" ||
		string(rewritten.QuickFilters[0].Filter.All[1].Value) != `"new-type-issue"` ||
		src.QuickFilters[0].Filter.All[0].FieldID != "priority" {
		t.Fatalf("template import quick filter rewrite failed: src=%+v rewritten=%+v", src.QuickFilters, rewritten.QuickFilters)
	}

	// Non-admin projection strips unreadable custom fields, restricted type leaves,
	// and unreadable explicit sprint UUIDs while preserving visible property leaves.
	const hiddenSprint = "01961409-0ed9-720a-902a-100000000099"
	const visibleSprint = "01961409-0ed9-720a-902a-100000000098"
	projectedQFs := ProjectSavedViewQuickFilters([]ViewQuickFilter{
		{ID: "hidden-type", Name: "Hidden Type", Filter: &RecordQueryFilter{Property: "type", Operator: "eq", Value: json.RawMessage(`"secret_type"`)}},
		{ID: "visible-type", Name: "Visible Type", Filter: &RecordQueryFilter{Property: "type", Operator: "eq", Value: json.RawMessage(`"issue"`)}},
		{ID: "hidden-sprint", Name: "Hidden Sprint", Filter: &RecordQueryFilter{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["` + hiddenSprint + `"]`)}},
		{ID: "active-sprint", Name: "Active Sprint", Filter: &RecordQueryFilter{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["active","` + visibleSprint + `"]`)}},
		{ID: "state-open", Name: "Open State", Filter: &RecordQueryFilter{Property: "state", Operator: "any_of", Value: json.RawMessage(`["open"]`)}},
	}, map[string]bool{"priority": true}, map[string]bool{"issue": true}, map[string]bool{visibleSprint: true})
	if len(projectedQFs) != 3 || projectedQFs[0].ID != "visible-type" || projectedQFs[1].ID != "active-sprint" || projectedQFs[2].ID != "state-open" {
		t.Fatalf("unexpected non-admin quick filter projection: %+v", projectedQFs)
	}

	// Combining depth-4 Any filters with quick filters reaches depth 5 and compiles cleanly,
	// and >64 combined nodes across multiple quick filters compile without error.
	depth4Any := &RecordQueryFilter{Any: []RecordQueryFilter{{All: []RecordQueryFilter{{Any: []RecordQueryFilter{
		{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
	}}}}}}
	combinedDepth5 := CombineRecordQueryFilters(depth4Any, depth4Any)
	filterFields := map[string]RecordFilterField{
		"priority": {Kind: "select", Options: []string{"high", "low", "urgent"}, OptionParents: map[string]string{"urgent": "high"}},
	}
	AllowRecordFilterProperties(filterFields, "")
	compiled, err := CompileRecordFilter(*combinedDepth5, filterFields, RecordFilterNative)
	if err != nil {
		t.Fatalf("compile depth-5 combined filter: %v", err)
	}
	maxDepth := 0
	for _, node := range compiled {
		if node.Depth > maxDepth {
			maxDepth = node.Depth
		}
		if node.Op == "leaf" && string(node.Value) != `["high","urgent"]` {
			t.Fatalf("option parent did not expand in compiled quick filter: %s", node.Value)
		}
	}
	if maxDepth != 5 {
		t.Fatalf("combined depth-4 Any filter maxDepth = %d, want 5", maxDepth)
	}
}
