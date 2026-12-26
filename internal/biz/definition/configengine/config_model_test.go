package configengine

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestOptionDisabledAndParentValidation(t *testing.T) {
	normalize := func(field Field) (Field, error) {
		field.Key = field.ID
		kind := Type{Fields: []Field{field}}
		err := NormalizeFields(&kind)
		return kind.Fields[0], err
	}

	// Valid 5-level cascading hierarchy with disabled branch and leaf.
	fiveLevels := Field{
		ID: "cat", Name: "分类", Kind: "select",
		Options: []Option{
			{ID: "l1", Label: "一级"},
			{ID: "l2", Label: "二级", ParentID: "l1"},
			{ID: "l3", Label: "三级", ParentID: "l2", Disabled: true},
			{ID: "l4", Label: "四级", ParentID: "l3"},
			{ID: "l5", Label: "五级", ParentID: "l4", Disabled: true},
		},
	}
	got, err := normalize(fiveLevels)
	if err != nil {
		t.Fatalf("valid 5-level cascading options rejected: %v", err)
	}
	if len(got.Options) != 5 || got.Options[1].ParentID != "l1" || !got.Options[2].Disabled || got.Options[4].ParentID != "l4" {
		t.Fatalf("unexpected normalized options: %+v", got.Options)
	}

	// Valid compound child with cascading and disabled options.
	compoundOK := Field{
		ID: "items", Name: "明细", Kind: CompoundFieldKind,
		Children: []CompoundFieldChild{{
			ID: "sub", Name: "子分类", Kind: "multi_select",
			Options: []Option{
				{ID: "p1", Label: "父项"},
				{ID: "c1", Label: "子项", ParentID: "p1", Disabled: true},
			},
		}},
	}
	if _, err := normalize(compoundOK); err != nil {
		t.Fatalf("valid compound child options rejected: %v", err)
	}

	invalidCases := []struct {
		name  string
		field Field
	}{
		{
			name: "depth 6 exceeds max",
			field: Field{
				ID: "cat", Name: "分类", Kind: "select",
				Options: []Option{
					{ID: "l1", Label: "1"},
					{ID: "l2", Label: "2", ParentID: "l1"},
					{ID: "l3", Label: "3", ParentID: "l2"},
					{ID: "l4", Label: "4", ParentID: "l3"},
					{ID: "l5", Label: "5", ParentID: "l4"},
					{ID: "l6", Label: "6", ParentID: "l5"},
				},
			},
		},
		{
			name: "missing parent",
			field: Field{
				ID: "cat", Name: "分类", Kind: "select",
				Options: []Option{{ID: "c1", Label: "子项", ParentID: "missing"}},
			},
		},
		{
			name: "self parent",
			field: Field{
				ID: "cat", Name: "分类", Kind: "select",
				Options: []Option{{ID: "a", Label: "A", ParentID: "a"}},
			},
		},
		{
			name: "two node cycle",
			field: Field{
				ID: "cat", Name: "分类", Kind: "select",
				Options: []Option{
					{ID: "a", Label: "A", ParentID: "b"},
					{ID: "b", Label: "B", ParentID: "a"},
				},
			},
		},
		{
			name: "three node cycle",
			field: Field{
				ID: "cat", Name: "分类", Kind: "multi_select",
				Options: []Option{
					{ID: "a", Label: "A", ParentID: "c"},
					{ID: "b", Label: "B", ParentID: "a"},
					{ID: "c", Label: "C", ParentID: "b"},
				},
			},
		},
		{
			name: "compound child cycle",
			field: Field{
				ID: "items", Name: "明细", Kind: CompoundFieldKind,
				Children: []CompoundFieldChild{{
					ID: "sub", Name: "子分类", Kind: "select",
					Options: []Option{
						{ID: "a", Label: "A", ParentID: "b"},
						{ID: "b", Label: "B", ParentID: "a"},
					},
				}},
			},
		},
		{
			name: "options on non-choice field",
			field: Field{
				ID: "note", Name: "备注", Kind: "text",
				Options: []Option{{ID: "a", Label: "A"}},
			},
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalize(tc.field); !errs.HasCode(err, "invalid_field_option") {
				t.Fatalf("expected invalid_field_option, got %v", err)
			}
		})
	}
}

func TestNumberFormatValidation(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	normalize := func(field Field) (Field, error) {
		field.Key = field.ID
		kind := Type{Fields: []Field{field}}
		err := NormalizeFields(&kind)
		return kind.Fields[0], err
	}

	// Valid on number, formula(number), and compound number child.
	numField, err := normalize(Field{
		ID: "cost", Name: "成本", Kind: "number",
		NumberFormat: &NumberFormat{Decimals: intPtr(2), Grouping: true, Style: "plain", Unit: " 元 "},
	})
	if err != nil {
		t.Fatalf("valid numberFormat rejected: %v", err)
	}
	if numField.NumberFormat == nil || *numField.NumberFormat.Decimals != 2 || !numField.NumberFormat.Grouping ||
		numField.NumberFormat.Style != "plain" || numField.NumberFormat.Unit != "元" {
		t.Fatalf("unexpected normalized numberFormat: %+v", numField.NumberFormat)
	}

	// Decimals 0 and 6, style percent, and 16-rune unit are accepted.
	for _, tc := range []NumberFormat{
		{Decimals: intPtr(0), Style: "percent"},
		{Decimals: intPtr(6), Unit: strings.Repeat("字", 16)},
	} {
		f := tc
		if _, err := normalize(Field{ID: "f1", Name: "数值", Kind: "number", NumberFormat: &f}); err != nil {
			t.Fatalf("valid format %+v rejected: %v", tc, err)
		}
	}

	// Empty object normalizes to absent (nil).
	emptyFmt, err := normalize(Field{ID: "plain", Name: "纯数字", Kind: "number", NumberFormat: &NumberFormat{}})
	if err != nil {
		t.Fatalf("empty numberFormat rejected: %v", err)
	}
	if emptyFmt.NumberFormat != nil {
		t.Fatalf("expected empty numberFormat to normalize to nil, got %+v", emptyFmt.NumberFormat)
	}

	// Allowed on formula with resultKind=number and on compound child of kind=number.
	formulaNum, err := normalize(Field{
		ID: "total", Name: "合计", Kind: "formula",
		Formula: &FormulaDefinition{
			ResultKind: "number",
			Expression: FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage("1")},
		},
		NumberFormat: &NumberFormat{Grouping: true},
	})
	if err != nil || formulaNum.NumberFormat == nil || !formulaNum.NumberFormat.Grouping {
		t.Fatalf("formula number format = (%+v, %v)", formulaNum.NumberFormat, err)
	}
	compoundNum, err := normalize(Field{
		ID: "rows", Name: "条目", Kind: CompoundFieldKind,
		Children: []CompoundFieldChild{{
			ID: "qty", Name: "数量", Kind: "number",
			NumberFormat: &NumberFormat{Decimals: intPtr(0), Unit: "个"},
		}},
	})
	if err != nil || compoundNum.Children[0].NumberFormat == nil || compoundNum.Children[0].NumberFormat.Unit != "个" {
		t.Fatalf("compound number child format = (%+v, %v)", compoundNum.Children[0].NumberFormat, err)
	}

	invalidCases := []struct {
		name  string
		field Field
	}{
		{"negative decimals", Field{ID: "n", Name: "N", Kind: "number", NumberFormat: &NumberFormat{Decimals: intPtr(-1)}}},
		{"decimals over 6", Field{ID: "n", Name: "N", Kind: "number", NumberFormat: &NumberFormat{Decimals: intPtr(7)}}},
		{"invalid style", Field{ID: "n", Name: "N", Kind: "number", NumberFormat: &NumberFormat{Style: "currency"}}},
		{"unit over 16 runes", Field{ID: "n", Name: "N", Kind: "number", NumberFormat: &NumberFormat{Unit: strings.Repeat("a", 17)}}},
		{"unit control char", Field{ID: "n", Name: "N", Kind: "number", NumberFormat: &NumberFormat{Unit: "a\nb"}}},
		{"on text field", Field{ID: "t", Name: "T", Kind: "text", NumberFormat: &NumberFormat{Grouping: true}}},
		{"on percentage field", Field{ID: "p", Name: "P", Kind: "percentage", NumberFormat: &NumberFormat{Grouping: true}}},
		{"on text formula", Field{ID: "f", Name: "F", Kind: "formula", Formula: &FormulaDefinition{ResultKind: "text", Expression: FormulaExpression{Op: "literal", Kind: "text", Value: json.RawMessage(`"x"`)}}, NumberFormat: &NumberFormat{Grouping: true}}},
		{"on non-number compound child", Field{ID: "c", Name: "C", Kind: CompoundFieldKind, Children: []CompoundFieldChild{{ID: "s", Name: "S", Kind: "text", NumberFormat: &NumberFormat{Grouping: true}}}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalize(tc.field); !errs.HasCode(err, "invalid_field") {
				t.Fatalf("expected invalid_field, got %v", err)
			}
		})
	}
}

func TestUnchangedDefinitionPreservesJSONAndDigest(t *testing.T) {
	def := ProjectDefinition{
		Revision: 1,
		Types: []ProjectWorkItemType{{
			ID: "bug", Key: "bug", Name: "缺陷",
			FieldBindings: []ProjectFieldBinding{
				{FieldID: "priority", DefaultValue: json.RawMessage(`"high"`)},
				{FieldID: "score"},
			},
			RoleIDs:           []string{"lead"},
			WorkflowIDs:       []string{"flow"},
			DefaultWorkflowID: "flow",
		}},
		Fields: []ProjectField{
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []Option{{ID: "high", Label: "高"}, {ID: "low", Label: "低"}}},
			{ID: "score", Key: "score", Name: "评分", Kind: "number"},
		},
		Roles: []ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []ProjectWorkflow{{
			ID: "flow", Key: "flow", Name: "缺陷流", InitialStatusID: "open",
			Statuses: []WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"},
				{ID: "working", Name: "处理中", Category: "in_progress"},
				{ID: "done", Name: "已完成", Category: "done"},
			},
			NodeFlow: &ProjectNodeFlow{
				StartNodeID: "n1", InProgressStatusID: "working", CompletedStatusID: "done",
				Nodes: []ProjectWorkflowNode{{ID: "n1", Name: "处理", Completion: "any", RoleIDs: []string{"lead"}}},
			},
		}},
		Forms:     []ProjectForm{},
		Relations: []Relation{},
	}
	if err := NormalizeProjectDefinition(&def); err != nil {
		t.Fatalf("first normalize: %v", err)
	}
	before, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	for _, unexpected := range []string{`"disabled"`, `"parentId"`, `"numberFormat"`, `"completionTips"`} {
		if strings.Contains(string(before), unexpected) {
			t.Fatalf("unchanged definition emitted %s: %s", unexpected, before)
		}
	}
	var roundTripped ProjectDefinition
	if err := json.Unmarshal(before, &roundTripped); err != nil {
		t.Fatal(err)
	}
	if err := NormalizeProjectDefinition(&roundTripped); err != nil {
		t.Fatalf("second normalize: %v", err)
	}
	after, err := json.Marshal(roundTripped)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatalf("unchanged definition JSON/digest drifted:\nbefore: %s\nafter:  %s", before, after)
	}
}
