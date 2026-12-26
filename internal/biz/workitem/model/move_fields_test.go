package model

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestPlanMoveFieldsPrecedence(t *testing.T) {
	source := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "auto"}, {FieldID: "selected"}, {FieldID: "options"}, {FieldID: "hidden"}, {FieldID: "formula"},
	}}
	target := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "summary"}, {FieldID: "tags"}, {FieldID: "notes", DefaultValue: json.RawMessage(`"default"`)},
	}}
	from := map[string]configmodel.Field{
		"auto":     {ID: "auto", Key: "summary", Kind: "text"},
		"selected": {ID: "selected", Key: "selected", Kind: "text"},
		"formula":  {ID: "formula", Key: "formula", Kind: FormulaFieldKind},
		"options": {ID: "options", Key: "tags", Kind: "multi_select", Options: []configmodel.Option{
			{ID: "same", Label: "Original"}, {ID: "different", Label: "Label"}, {ID: "manual", Label: "Override"},
			{ID: "lost", Label: "Disabled"}, {ID: "also", Label: "Other"},
		}},
	}
	to := map[string]configmodel.Field{
		"summary": {ID: "summary", Key: "summary", Kind: "text"},
		"notes":   {ID: "notes", Key: "notes", Kind: "text"},
		"tags": {ID: "tags", Key: "tags", Kind: "multi_select", Options: []configmodel.Option{
			{ID: "same", Label: "Renamed"}, {ID: "new", Label: "Label"}, {ID: "manual", Label: "Override"},
			{ID: "dest", Label: "Destination"}, {ID: "lost", Label: "Disabled", Disabled: true}, {ID: "fallback", Label: "Disabled"},
		}},
	}
	values := map[string]json.RawMessage{
		"auto":     json.RawMessage(`"discarded"`),
		"selected": json.RawMessage(`"chosen"`),
		"options":  json.RawMessage(`["same","different","manual","lost","also"]`),
		"hidden":   json.RawMessage(`"secret"`),
		"formula":  json.RawMessage(`12`),
	}
	input := RecordMoveInput{
		FieldMapping: []RecordTypeChangeFieldMapping{{SourceFieldID: "selected", TargetFieldID: "summary"}},
		OptionMapping: []RecordMoveOptionMapping{
			{SourceFieldID: "options", SourceOptionID: "manual", TargetOptionID: "dest"},
			{SourceFieldID: "options", SourceOptionID: "also", TargetOptionID: "dest"},
		},
	}
	plan, err := PlanMoveFields(source, target, from, to, values, input, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Values) != 2 || string(plan.Values["summary"]) != `"chosen"` || string(plan.Values["tags"]) != `["same","new","dest"]` {
		t.Fatalf("unexpected values: %v", plan.Values)
	}
	if len(plan.Previews) != 2 || plan.Previews[0].SourceFieldID != "selected" || plan.Previews[0].TargetFieldID == nil ||
		*plan.Previews[0].TargetFieldID != "summary" || plan.Previews[1].SourceFieldID != "options" ||
		!slices.Equal(plan.DroppedFieldIDs, []string{"auto"}) || plan.DroppedMemberIDs == nil {
		t.Fatalf("unexpected field preview: %+v", plan)
	}
	want := RecordMoveDroppedOption{SourceFieldID: "options", TargetFieldID: "tags", SourceOptionID: "lost", Label: "Disabled"}
	if !slices.Equal(plan.DroppedOptions, []RecordMoveDroppedOption{want}) {
		t.Errorf("unexpected dropped options: %+v", plan.DroppedOptions)
	}
}

func TestPlanMoveFieldsSkipsEmptyBindings(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "absent"}, {FieldID: "cleared"}, {FieldID: "unmatched"}, {FieldID: "files"},
		{FieldID: "members"}, {FieldID: "options"},
	}}
	from := map[string]configmodel.Field{
		"absent":    {ID: "absent", Key: "absent", Kind: "text"},
		"cleared":   {ID: "cleared", Key: "cleared", Kind: "text"},
		"unmatched": {ID: "unmatched", Key: "unmatched", Kind: "text"},
		"files":     {ID: "files", Key: "files", Kind: AttachmentFieldKind},
		"members":   {ID: "members", Key: "members", Kind: "multi_member"},
		"options":   {ID: "options", Key: "options", Kind: "multi_select"},
	}
	to := map[string]configmodel.Field{"absent": from["absent"], "cleared": from["cleared"], "options": from["options"]}
	values := map[string]json.RawMessage{
		"cleared":   json.RawMessage(`null`),
		"unmatched": json.RawMessage(`null`),
		"files":     json.RawMessage(`[ ]`),
		"members":   json.RawMessage(`[]`),
		"options":   json.RawMessage(`[]`),
	}
	plan, err := PlanMoveFields(kind, kind, from, to, values, RecordMoveInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Values) != 0 || plan.Previews == nil || len(plan.Previews) != 0 ||
		plan.DroppedFieldIDs == nil || len(plan.DroppedFieldIDs) != 0 {
		t.Fatalf("empty bindings affected the preview: %+v", plan)
	}
}

func TestPlanMoveFieldsRejectsUnavailableMappings(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "choice"}, {FieldID: "name"}}}
	fields := map[string]configmodel.Field{
		"name": {ID: "name", Key: "name", Kind: "text"},
		"choice": {ID: "choice", Key: "choice", Kind: "select", Options: []configmodel.Option{
			{ID: "source"}, {ID: "parent"}, {ID: "child", ParentID: "parent"},
			{ID: "off", Disabled: true}, {ID: "unavailable", ParentID: "off"},
		}},
	}
	for _, id := range []string{"unknown", "name"} {
		input := RecordMoveInput{FieldMapping: []RecordTypeChangeFieldMapping{{SourceFieldID: id, TargetFieldID: "choice"}}}
		if _, err := PlanMoveFields(kind, kind, fields, fields, nil, input, nil); !errs.HasCode(err, "invalid_move_field_mapping") {
			t.Errorf("source field %s returned %v", id, err)
		}
	}
	for _, mapping := range []RecordMoveOptionMapping{
		{SourceFieldID: "choice", SourceOptionID: "unknown", TargetOptionID: "child"},
		{SourceFieldID: "choice", SourceOptionID: "source", TargetOptionID: "parent"},
		{SourceFieldID: "choice", SourceOptionID: "source", TargetOptionID: "unavailable"},
		{SourceFieldID: "name", SourceOptionID: "source", TargetOptionID: "child"},
	} {
		input := RecordMoveInput{OptionMapping: []RecordMoveOptionMapping{mapping}}
		if _, err := PlanMoveFields(kind, kind, fields, fields, nil, input, nil); !errs.HasCode(err, "invalid_move_option_mapping") {
			t.Errorf("option mapping %+v returned %v", mapping, err)
		}
	}
}

func TestPlanMoveFieldsFiltersMembersAndFiles(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "watchers"}, {FieldID: "owner"}, {FieldID: "files"}, {FieldID: "steps"},
	}}
	fields := map[string]configmodel.Field{
		"watchers": {ID: "watchers", Key: "watchers", Kind: "multi_member"},
		"owner":    {ID: "owner", Key: "owner", Kind: "member"},
		"files":    {ID: "files", Key: "files", Kind: AttachmentFieldKind},
		"steps": {ID: "steps", Key: "steps", Kind: CompoundFieldKind, Children: []configmodel.CompoundFieldChild{
			{ID: "who", Name: "Owner", Kind: "member", Required: true},
			{ID: "spec", Name: "Spec", Kind: AttachmentFieldKind},
		}},
	}
	values := map[string]json.RawMessage{
		"watchers": json.RawMessage(`["outside","inside"]`),
		"owner":    json.RawMessage(`"outside"`),
		"files":    json.RawMessage(`["01961409-0ed9-720a-a02a-100000000001"]`),
		"hidden":   json.RawMessage(`["01961409-0ed9-720a-a02a-100000000003"]`),
		"steps":    json.RawMessage(`[{"who":"inside","spec":["01961409-0ed9-720a-a02a-100000000002"]},{"who":"absent","spec":["01961409-0ed9-720a-a02a-100000000001"]}]`),
	}
	plan, err := PlanMoveFields(kind, kind, fields, fields, values, RecordMoveInput{}, map[string]bool{"inside": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Values) != 2 || string(plan.Values["watchers"]) != `["inside"]` || string(plan.Values["steps"]) != `[{"who":"inside"}]` ||
		!slices.Equal(plan.DroppedMemberIDs, []string{"absent", "outside"}) || !slices.Equal(plan.DroppedFieldIDs, []string{"files", "owner"}) {
		t.Fatalf("unexpected move plan: %+v", plan)
	}
	if count := CountMoveAttachmentFiles(fields, values); count != 2 {
		t.Fatalf("visible file count = %d, want 2", count)
	}
}
