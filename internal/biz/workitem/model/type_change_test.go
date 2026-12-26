package model

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestTypeChangeBlockers(t *testing.T) {
	before := Record{TypeID: "task"}
	kinds := map[string]configmodel.ProjectWorkItemType{
		"task":    {ID: "task", IsTask: true},
		"request": {ID: "request", Disabled: true},
	}
	got := TypeChangeBlockers(before, true, "request", kinds)
	want := []string{"record_type_change_deleted", "record_type_change_target_type_disabled", "record_type_change_task_kind_mismatch"}
	if len(got) != len(want) {
		t.Fatalf("blockers: %v", got)
	}
	for i, code := range want {
		if got[i].Code != code {
			t.Errorf("blocker %d = %s, want %s", i, got[i].Code, code)
		}
	}
}

func TestResolveTypeChangeStatus(t *testing.T) {
	flow := RecordFlowSnapshot{
		InitialStatusID: "open",
		Statuses:        []configmodel.WorkflowStatus{{ID: "open"}, {ID: "done"}},
	}
	for _, tc := range []struct {
		current, requested, want string
		nodes                    bool
	}{
		{"done", "", "done", false},
		{"removed", "", "open", false},
		{"done", "open", "open", false},
		{"done", "removed", "", false},
		{"done", "", "open", true},
		{"done", "open", "open", true},
		{"done", "done", "", true},
	} {
		target := flow
		if tc.nodes {
			target.NodeFlow = &configmodel.ProjectNodeFlow{}
		}
		if got, err := ResolveTypeChangeStatus(tc.current, target, tc.requested); got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("status for %+v = %q, %v", tc, got, err)
		}
	}
}

func TestPlanTypeChangeFields(t *testing.T) {
	source := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "automatic"}, {FieldID: "explicit"}, {FieldID: "labels"},
	}}
	target := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "name", DefaultValue: json.RawMessage(`"default"`)},
		{FieldID: "tags"},
		{FieldID: "notes", DefaultValue: json.RawMessage(`"notes"`)},
	}}
	from := map[string]configmodel.Field{
		"automatic": {ID: "automatic", Key: "title", Kind: "text"},
		"explicit":  {ID: "explicit", Key: "other", Kind: "text"},
		"labels": {ID: "labels", Key: "category", Kind: "multi_select", Options: []configmodel.Option{
			{ID: "same", Label: "First"}, {ID: "old", Label: "Second"}, {ID: "disabled", Label: "Third"},
		}},
	}
	to := map[string]configmodel.Field{
		"name":  {ID: "name", Key: "title", Kind: "text"},
		"notes": {ID: "notes", Key: "notes", Kind: "text"},
		"tags": {ID: "tags", Key: "category", Kind: "multi_select", Options: []configmodel.Option{
			{ID: "same", Label: "Renamed"}, {ID: "new", Label: "Second"},
			{ID: "disabled", Label: "Third", Disabled: true}, {ID: "fallback", Label: "Third"},
		}},
	}
	before := Record{Values: map[string]json.RawMessage{
		"automatic": json.RawMessage(`"automatic"`),
		"explicit":  json.RawMessage(`"explicit"`),
		"labels":    json.RawMessage(`["same","old","disabled"]`),
	}}
	input := RecordTypeChangeInput{FieldMappings: []RecordTypeChangeFieldMapping{{SourceFieldID: "explicit", TargetFieldID: "name"}}}
	plan, err := PlanTypeChangeFields(before, input, source, target, from, to, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Targets["automatic"] != "" || plan.Targets["explicit"] != "name" || string(plan.Values["name"]) != `"explicit"` ||
		string(plan.Values["tags"]) != `["same","new"]` || string(plan.Values["notes"]) != `"notes"` ||
		!slices.Equal(plan.DroppedFieldIDs, []string{"automatic", "labels"}) {
		t.Fatalf("unexpected mappings, options or defaults: %+v", plan)
	}

	input.Values = map[string]json.RawMessage{"name": json.RawMessage(`"caller"`), "notes": json.RawMessage("null")}
	plan, err = PlanTypeChangeFields(before, input, source, target, from, to, nil)
	if err != nil || string(plan.Values["name"]) != `"caller"` || plan.Values["notes"] != nil {
		t.Fatalf("caller overrides: %+v, %v", plan, err)
	}
	input.Values["name"] = json.RawMessage("false")
	_, err = PlanTypeChangeFields(before, input, source, target, from, to, nil)
	var issue FieldIssue
	if !errs.HasCode(err, "invalid_field_value") || !errors.As(err, &issue) || !slices.Equal(issue.IDs, []string{"name"}) {
		t.Fatalf("invalid override: %v, %+v", err, issue)
	}
	input.FieldMappings[0].TargetFieldID = "tags"
	_, err = PlanTypeChangeFields(before, input, source, target, from, to, nil)
	if !errs.HasCode(err, "invalid_type_change_field_mapping") {
		t.Fatalf("incompatible mapping: %v", err)
	}
}

func TestMissingTypeChangeFields(t *testing.T) {
	form := &configmodel.ProjectForm{Fields: []configmodel.ProjectFormField{
		{FieldID: "comment", RequiredWhen: &configmodel.ProjectFormCondition{FieldID: "flag", Equals: json.RawMessage("true")}},
	}}
	fields := map[string]configmodel.Field{"comment": {ID: "comment", Kind: "text"}}
	values := map[string]json.RawMessage{"flag": json.RawMessage("true"), "comment": json.RawMessage(`"  "`)}
	if got := MissingTypeChangeFields(form, configmodel.ProjectWorkItemType{}, fields, values); !slices.Equal(got, []string{"comment"}) {
		t.Fatalf("missing required fields: %v", got)
	}
}
