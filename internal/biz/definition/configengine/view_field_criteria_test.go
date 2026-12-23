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
