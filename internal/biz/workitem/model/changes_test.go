package model

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestBatchChanges(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"values":{"x":{"set":null}}}`, true},
		{`{"values":{"x":{"set":[]}},"assigneeIds":{"set":[]},"sprintId":null}`, true},
		{`{"values":{"x":{"add":["Hi"],"remove":["hi"]}}}`, true},
		{`{"sprintId":"019568c3-d4e5-7011-8a22-000000000001"}`, true},
		{`{"sprintId":""}`, false},
		{`{"values":{}}`, false},
		{`{"values":{"x":{}}}`, false},
		{`{"values":{"x":{"add":[]}}}`, false},
		{`{"values":{"x":{"remove":["a","a"]}}}`, false},
		{`{"values":{"x":{"add":["a"],"remove":["a"]}}}`, false},
		{`{"values":{"x":{"set":null,"remove":["a"]}}}`, false},
		{`{"assigneeIds":{"remove":["a"],"add":["a"]}}`, false},
		{`{"assigneeIds":{"remove":[],"add":["a"]}}`, false},
		{`{"assigneeIds":{"set":["a","a"]}}`, false},
		{`{"assigneeIds":{"set":[],"add":["a"]}}`, false},
		{`{"assigneeIds":{"remove":["not valid"]}}`, false},
	} {
		var row RecordBatchUpdateItem
		err := json.Unmarshal([]byte(tc.raw), &row)
		if err == nil {
			err = row.ValidateChanges()
		}
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.raw, err)
		}
		if tc.valid {
			got, err := json.Marshal(row)
			if err != nil || !strings.Contains(string(got), tc.raw[1:len(tc.raw)-1]) {
				t.Errorf("operation lost in %s: %s %v", tc.raw, got, err)
			}
		}
	}
}

func TestResolveBatchField(t *testing.T) {
	ids := func(n int) []string {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf("value%d", i)
		}
		return list
	}
	for _, tc := range []struct {
		kind, before string
		change       RecordBatchFieldChange
		want, code   string
	}{
		{"tags", `["Hi","b","a"]`, RecordBatchFieldChange{Add: []string{"hi", "a", "C"}, Remove: []string{"b", "absent"}}, `["Hi","a","hi","C"]`, ""},
		{"multi_select", `["z","x"]`, RecordBatchFieldChange{Add: []string{"y", "z"}, Remove: []string{"x"}}, `["z","y"]`, ""},
		{"multi_member", "", RecordBatchFieldChange{Remove: []string{"a"}}, "null", ""},
		{"multi_member", "", RecordBatchFieldChange{Add: []string{"a"}}, `["a"]`, ""},
		{"tags", `["a"]`, RecordBatchFieldChange{Remove: []string{"a"}}, `[]`, ""},
		{"tags", `["a"]`, RecordBatchFieldChange{Add: ids(50)}, "", "invalid_field_value"},
		{"tags", "", RecordBatchFieldChange{Remove: ids(51)}, "", "invalid_field_value"},
		{"tags", "", RecordBatchFieldChange{Add: []string{strings.Repeat("界", 65)}}, "", "invalid_field_value"},
		{"multi_select", `["a"]`, RecordBatchFieldChange{Add: ids(100)}, "", "invalid_field_value"},
		{"multi_member", "", RecordBatchFieldChange{Remove: []string{"bad id"}}, "", "invalid_field_value"},
		{"text", "", RecordBatchFieldChange{Add: []string{"a"}}, "", "invalid_field_value"},
		{"attachment", "", RecordBatchFieldChange{Set: json.RawMessage("null")}, "null", ""},
		{"attachment", "", RecordBatchFieldChange{Set: json.RawMessage("[]")}, "", "batch_attachment_reference"},
		{"attachment", "", RecordBatchFieldChange{Add: []string{"a"}}, "", "batch_attachment_reference"},
	} {
		got, err := tc.change.Resolve(configmodel.Field{Kind: tc.kind}, json.RawMessage(tc.before))
		if string(got) != tc.want || tc.code == "" && err != nil || tc.code != "" && !errs.HasCode(err, tc.code) {
			t.Errorf("%s %v: got %s, %v", tc.kind, tc.change, got, err)
		}
	}
	before := ids(50)
	change := RecordBatchAssigneeChange{Add: []string{"new"}}
	if _, err := change.Resolve(before); !errs.HasCode(err, "too_many_assignees") {
		t.Errorf("assignee overflow: %v", err)
	}
	change.Remove = []string{"value1"}
	if got, err := change.Resolve(before); err != nil || len(got) != 50 || slices.Contains(got, "value1") || !slices.Contains(got, "new") {
		t.Errorf("replace: %v %v", got, err)
	}
}

func TestTransitionEdits(t *testing.T) {
	fields := make(map[string]json.RawMessage)
	for i := range 81 {
		fields[fmt.Sprintf("field%d", i)] = json.RawMessage("null")
	}
	for _, tc := range []struct {
		item RecordBatchTransitionItem
		code string
	}{
		{RecordBatchTransitionItem{AssigneeIDs: []string{}}, ""},
		{RecordBatchTransitionItem{AssigneeIDs: []string{"a", "a"}}, "invalid_record_batch_transition"},
		{RecordBatchTransitionItem{Values: fields}, "invalid_fields"},
		{RecordBatchTransitionItem{TransitionValues: fields}, "invalid_fields"},
		{RecordBatchTransitionItem{Values: map[string]json.RawMessage{"x": nil}, TransitionValues: map[string]json.RawMessage{"x": nil}}, "duplicate_transition_field"},
	} {
		err := tc.item.ValidateEdits()
		if tc.code == "" && err != nil || tc.code != "" && !errs.HasCode(err, tc.code) {
			t.Errorf("want %s, got %v", tc.code, err)
		}
	}
}

func TestBatchSprintRules(t *testing.T) {
	flow := &configmodel.Workflow{Statuses: []configmodel.WorkflowStatus{{ID: "ready", Category: "todo"}, {ID: "active", Category: "in_progress"}, {ID: "closed", Category: "done"}}}
	for _, tc := range []struct {
		status                  string
		target, frozen, allowed bool
	}{
		{"ready", true, false, true}, {"active", true, false, true}, {"closed", false, false, true}, {"closed", true, false, false}, {"active", false, true, false}, {"missing", true, false, false},
	} {
		record := Record{ID: "s", TypeID: "iteration", Workflow: flow, Status: tc.status}
		if tc.frozen {
			record.Freeze = &RecordFreeze{}
		}
		if err := CheckSprintEndpoint(record, "iteration", tc.target); (err == nil) != tc.allowed {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	capacity := SprintCapacity{Active: true, Open: MaxSprintScopeItems - 1, Links: map[string]int{}}
	one := 1
	if err := capacity.Admit("story", &one); err != nil {
		t.Fatal(err)
	}
	if err := capacity.Admit("story", &one); !errs.HasCode(err, "relation_limit") {
		t.Fatal(err)
	}
	if err := capacity.Admit("bug", nil); !errs.HasCode(err, "sprint_too_large") {
		t.Fatal(err)
	}
}
