package configengine

import (
	"encoding/json"
	"strings"
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestCompoundFieldShapeAndValues(t *testing.T) {
	field := Field{ID: "deliverables", Key: "deliverables", Name: "交付物", Kind: compoundFieldKind, Children: []CompoundFieldChild{
		{ID: "name", Name: " 名称 ", Kind: "text", Required: true},
		{ID: "approved", Name: "审批", Kind: "boolean", Required: true},
		{ID: "rating", Name: "质检等级", Kind: "select", Options: []Option{{ID: "a", Label: " A "}}},
		{ID: "price", Name: "价格", Kind: "number"},
	}}
	kind := Type{Fields: []Field{field}}
	if err := normalizeFields(&kind); err != nil {
		t.Fatal(err)
	}
	field = kind.Fields[0]
	if field.CompoundLayout != "list" || field.Children[0].Name != "名称" || field.Children[2].Options[0].Label != "A" {
		t.Fatalf("normalization did not preserve and clean compound metadata: %+v", field)
	}
	for _, test := range []struct {
		name  string
		value string
		valid bool
	}{
		{"exact numbers and ordered rows", `[{"name":"输出甲","approved":false,"rating":"a","price":9007199254740991.00003},{"name":"输出乙","approved":true}]`, true},
		{"optional empty", `[]`, true},
		{"row limit", `[` + strings.Repeat(`{"name":"x","approved":false},`, 50) + `{"name":"x","approved":false}]`, false},
		{"non-array", `{}`, false},
		{"empty row", `[{}]`, false},
		{"row is not an object", `[null]`, false},
		{"missing required child", `[{"name":"输出"}]`, false},
		{"unknown child", `[{"name":"输出","approved":false,"extra":"no"}]`, false},
		{"duplicate child by decoded key", `[{"name":"输出","\u006eame":"重名","approved":false}]`, false},
		{"invalid option", `[{"name":"输出","approved":false,"rating":"b"}]`, false},
		{"optional cell must be omitted instead of null", `[{"name":"输出","approved":false,"price":null}]`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateSnapshotFieldValue(field, json.RawMessage(test.value))
			if (err == nil) != test.valid {
				t.Fatalf("validation returned %v, want valid %t", err, test.valid)
			}
		})
	}
	field.Required = true
	if err := validateSnapshotFieldValue(field, json.RawMessage(`[]`)); err == nil {
		t.Fatal("empty array satisfies a required compound field")
	}
	for _, test := range []struct {
		name  string
		field Field
	}{
		{"no children", Field{Kind: compoundFieldKind}},
		{"bad layout", Field{Kind: compoundFieldKind, CompoundLayout: "cards", Children: field.Children}},
		{"duplicate child id", Field{Kind: compoundFieldKind, Children: []CompoundFieldChild{field.Children[0], field.Children[0]}}},
		{"nested compound", Field{Kind: compoundFieldKind, Children: []CompoundFieldChild{{ID: "nested", Name: "Nested", Kind: compoundFieldKind}}}},
		{"child attachment", Field{Kind: compoundFieldKind, Children: []CompoundFieldChild{{ID: "file", Name: "File", Kind: attachmentFieldKind}}}},
		{"metadata on scalar", Field{Kind: "text", CompoundLayout: "list", Children: field.Children}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := normalizeCompoundField(&test.field); err == nil {
				t.Fatalf("accepted invalid metadata: %+v", test.field)
			}
		})
	}
}

func TestCompoundMemberReferencesAreScopedToTheChildAndCount(t *testing.T) {
	field := Field{Kind: compoundFieldKind, Children: []CompoundFieldChild{
		{ID: "owner", Name: "负责人", Kind: "member"},
		{ID: "reviewers", Name: "验收人", Kind: "multi_member"},
	}}
	before := json.RawMessage(`[{"owner":"old-owner","reviewers":["reviewer"]}]`)
	after := json.RawMessage(`[{"owner":"old-owner"},{"owner":"old-owner","reviewers":["reviewer","fresh","old-owner"]}]`)
	newMembers := map[string]struct{}{}
	workitemmodel.CollectNewFieldMembers(newMembers, field, before, after)
	if _, added := newMembers["old-owner"]; !added {
		t.Fatal("moving or repeating a member must recheck membership")
	}
	if _, added := newMembers["fresh"]; !added || len(newMembers) != 2 {
		t.Fatalf("unexpected new references: %v", newMembers)
	}
	if fieldValueReferencesMembers(field, json.RawMessage(`[{"reviewers":[]}]`)) || !fieldValueReferencesMembers(field, before) {
		t.Fatal("portable values may contain no person references")
	}
}

func TestCompoundFieldDefinitionDefaults(t *testing.T) {
	field := ProjectField{ID: "deliverables", Key: "deliverables", Name: "交付物", Kind: compoundFieldKind, CompoundLayout: "form",
		Children: []CompoundFieldChild{{ID: "caption", Name: "说明", Kind: "text", Required: true}, {ID: "owner", Name: "负责人", Kind: "member"}}}
	defaultValue := json.RawMessage(`[ {"caption":"交付说明"} ]`)
	binding := ProjectFieldBinding{FieldID: field.ID, Required: true, DefaultValue: defaultValue}
	kind := ProjectWorkItemType{ID: "work", Key: "work", Name: "工作项", FieldBindings: []ProjectFieldBinding{binding}}
	configuration := ProjectDefinition{Types: []ProjectWorkItemType{kind}, Fields: []ProjectField{field}}
	if err := normalizeProjectDefinition(&configuration); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectBoundDefault(field, binding); err != nil {
		t.Fatal(err)
	}
	values, err := recordDefaults(nil, configuration, configuration.Types[0])
	if err != nil || string(values[field.ID]) != string(defaultValue) {
		t.Fatalf("work item lost compound default: %s %v", values[field.ID], err)
	}
	binding.DefaultValue = json.RawMessage(`[{"caption":"说明","owner":"cross-project-identity"}]`)
	if err := validateProjectBoundDefault(field, binding); err == nil {
		t.Fatal("configured default could migrate concrete member identities into projects")
	}
}
