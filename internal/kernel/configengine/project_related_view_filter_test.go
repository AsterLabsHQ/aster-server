package configengine

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestValidateProjectRelatedViewFilterAtPublication(t *testing.T) {
	for _, test := range []struct{ fieldID, operand, errorCode string }{
		{"priority", `"high"`, ""},
		{"priority", `"unknown-option"`, "invalid_record_filter"},
		{"reference", `"REQ-001"`, "invalid_project_related_view_filter_field"},
	} {
		t.Run(test.fieldID+"/"+test.operand, func(t *testing.T) {
			config := ProjectDefinition{
				Types: []ProjectWorkItemType{
					{ID: "request", Key: "request", Name: "需求", FieldBindings: []ProjectFieldBinding{{FieldID: "reference"}}, DetailFormID: "detail"},
					{ID: "issue", Key: "issue", Name: "缺陷", FieldBindings: []ProjectFieldBinding{{FieldID: "priority"}}},
				},
				Fields: []ProjectField{
					{ID: "reference", Key: "reference", Name: "需求编号", Kind: "text"},
					{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []Option{{ID: "high", Label: "高"}}},
				},
				Relations: []Relation{{ID: "issues", Name: "关联缺陷", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "issue"}},
				Forms: []ProjectForm{{ID: "detail", Key: "detail", TypeID: "request", Name: "需求详情", Context: "detail",
					DetailLayout: &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{{ID: "issues", Name: "缺陷", RelatedViews: []ProjectDetailRelatedView{{
						ID: "review", Name: "验收列表", Columns: []ProjectRelatedViewColumn{{Kind: "title"}},
						Sources: []ProjectDetailRelatedViewSource{{ID: "primary", Name: "缺陷", RelationID: "issues", Direction: "outbound",
							Filter: &RecordQueryFilter{All: []RecordQueryFilter{{FieldID: test.fieldID, Operator: "eq", Value: json.RawMessage(test.operand)}}}}},
					}}}}},
				}},
			}
			if err := normalizeProjectDefinition(&config); err != nil {
				t.Fatal(err)
			}
			err := validateProjectPublication(config)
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
