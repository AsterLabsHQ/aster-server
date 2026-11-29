package store

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestValidateSpaceRelatedViewFilterAtPublication(t *testing.T) {
	for _, test := range []struct{ fieldID, operand, errorCode string }{
		{"priority", `"high"`, ""},
		{"priority", `"unknown-option"`, "invalid_record_filter"},
		{"reference", `"REQ-001"`, "invalid_space_related_view_filter_field"},
	} {
		t.Run(test.fieldID+"/"+test.operand, func(t *testing.T) {
			config := SpaceConfiguration{
				Types: []SpaceType{
					{ID: "request", Key: "request", Name: "需求", FieldBindings: []SpaceFieldBinding{{FieldID: "reference"}}, DetailFormID: "detail"},
					{ID: "issue", Key: "issue", Name: "缺陷", FieldBindings: []SpaceFieldBinding{{FieldID: "priority"}}},
				},
				Fields: []SpaceField{
					{ID: "reference", Key: "reference", Name: "需求编号", Kind: "text"},
					{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []Option{{ID: "high", Label: "高"}}},
				},
				Relations: []Relation{{ID: "issues", Name: "关联缺陷", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "issue"}},
				Forms: []SpaceForm{{ID: "detail", Key: "detail", TypeID: "request", Name: "需求详情", Context: "detail",
					DetailLayout: &SpaceDetailLayout{Tabs: []SpaceDetailTab{{ID: "issues", Name: "缺陷", RelatedViews: []SpaceDetailRelatedView{{
						ID: "review", Name: "验收列表", Columns: []SpaceRelatedViewColumn{{Kind: "title"}},
						Sources: []SpaceDetailRelatedViewSource{{ID: "primary", Name: "缺陷", RelationID: "issues", Direction: "outbound",
							Filter: &RecordQueryFilter{All: []RecordQueryFilter{{FieldID: test.fieldID, Operator: "eq", Value: json.RawMessage(test.operand)}}}}},
					}}}}},
				}},
			}
			if err := normalizeSpaceConfiguration(&config); err != nil {
				t.Fatal(err)
			}
			err := validateSpacePublication(config)
			if test.errorCode == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != test.errorCode {
				t.Fatalf("expected %s for filter on %s, got %v", test.errorCode, test.fieldID, err)
			}
		})
	}
}
