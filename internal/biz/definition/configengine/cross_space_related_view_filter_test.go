package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestCrossSpaceRelatedViewPortableFilterValidation(t *testing.T) {
	valid := CrossSpaceRelatedViewFilter{All: []CrossSpaceRelatedViewFilter{
		{FieldKey: "ratio", FieldKind: "number", Operator: "gte", Value: json.RawMessage(" 1000.00 ")},
		{FieldKey: "severity", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"Needs review"`)},
		{FieldKey: "label", FieldKind: "multi_select", Operator: "contains", Value: json.RawMessage(`"待复核"`)},
	}}
	source := ProjectDetailRelatedViewSource{ID: "remote", Name: "交付物", CrossSpaceFieldID: "deliveries", CrossSpaceFilter: &valid}
	if err := NormalizeProjectRelatedViewSource(&source); err != nil {
		t.Fatal(err)
	}
	if string(source.CrossSpaceFilter.All[0].Value) != "1e3" || string(source.CrossSpaceFilter.All[1].Value) != `"Needs review"` {
		t.Fatalf("numeric or display operands did not normalize as expected: %+v", source.CrossSpaceFilter.All)
	}
	clone := cloneCrossSpaceRelatedViewFilter(source.CrossSpaceFilter)
	clone.All[0].Value[0] = '2'
	if string(source.CrossSpaceFilter.All[0].Value) != "1e3" {
		t.Fatal("cloning the filter modifies the source")
	}
	for _, test := range []struct {
		name   string
		filter CrossSpaceRelatedViewFilter
	}{
		{"empty group", CrossSpaceRelatedViewFilter{Any: []CrossSpaceRelatedViewFilter{}}},
		{"multiple group kinds", CrossSpaceRelatedViewFilter{Any: valid.All, All: valid.All}},
		{"group with leaf", CrossSpaceRelatedViewFilter{Any: valid.All, FieldKind: "text"}},
		{"bad key", CrossSpaceRelatedViewFilter{FieldKey: "bad key", FieldKind: "text", Operator: "is_empty"}},
		{"bad field kind", CrossSpaceRelatedViewFilter{FieldKey: "person", FieldKind: "member", Operator: "is_set"}},
		{"invalid choice comparator", CrossSpaceRelatedViewFilter{FieldKey: "severity", FieldKind: "select", Operator: "gte", Value: json.RawMessage(`"需求"`)}},
		{"blank label", CrossSpaceRelatedViewFilter{FieldKey: "severity", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`" "`)}},
		{"single label used as an array", CrossSpaceRelatedViewFilter{FieldKey: "label", FieldKind: "multi_select", Operator: "eq", Value: json.RawMessage(`"需求"`)}},
		{"null in array", CrossSpaceRelatedViewFilter{FieldKey: "label", FieldKind: "multi_select", Operator: "eq", Value: json.RawMessage(`["需求",null]`)}},
		{"explicit null for emptiness", CrossSpaceRelatedViewFilter{FieldKey: "label", FieldKind: "multi_select", Operator: "is_empty", Value: json.RawMessage(`null`)}},
		{"too many levels", CrossSpaceRelatedViewFilter{All: []CrossSpaceRelatedViewFilter{{All: []CrossSpaceRelatedViewFilter{{All: []CrossSpaceRelatedViewFilter{valid}}}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := NormalizeCrossSpaceRelatedViewFilterWithAnchor(&test.filter, false)
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "invalid_record_filter" {
				t.Fatalf("expected invalid_record_filter, got %v", err)
			}
		})
	}
	source.CrossSpaceFieldID, source.RelationID, source.Direction = "", "local", recordLinkOutbound
	err := NormalizeProjectRelatedViewSource(&source)
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != "invalid_project_related_view_sources" {
		t.Fatalf("local source with portable filter escaped validation: %v", err)
	}
}
