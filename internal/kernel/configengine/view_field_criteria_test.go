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
