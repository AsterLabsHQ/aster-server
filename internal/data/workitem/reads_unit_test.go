package workitem

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestProjectDetailRelatedViewsOmitsDefinitionInternals(t *testing.T) {
	view := configmodel.ProjectDetailRelatedView{
		ID:   "outputs",
		Name: "交付物",
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{
				ID:          "primary",
				Name:        "本地交付物",
				RelationID:  "outputs",
				Direction:   recordLinkOutbound,
				WorkflowIDs: []string{"acceptance", "review"},
				Filter:      &configmodel.RecordQueryFilter{FieldID: "rating", Operator: "is_set"},
			},
			{
				ID:                "supplier",
				Name:              "供应方项目",
				CrossSpaceFieldID: "supplier-artifact",
				WorkflowIDs:       []string{"supplier-review"},
			},
		},
		Columns: []configmodel.ProjectRelatedViewColumn{
			{Kind: "title"},
			{
				Kind:      "field",
				ID:        "review-rating",
				Name:      "评级",
				FieldKind: "number",
				Mappings: []configmodel.ProjectRelatedViewColumnMapping{
					{SourceID: "primary", FieldID: "rating"},
					{SourceID: "supplier", FieldKey: "review-rating"},
				},
			},
		},
	}
	projected := projectDetailRelatedViews([]configmodel.ProjectDetailRelatedView{view}, "", nil)[0]
	raw, err := json.Marshal(projected)
	if err != nil {
		t.Fatal(err)
	}
	if len(projected.Sources) != 2 || projected.Sources[0].Name != "本地交付物" ||
		bytes.Contains(raw, []byte(`"filter"`)) || bytes.Contains(raw, []byte(`"workflowIds"`)) ||
		len(projected.Columns) != 1 {
		t.Fatalf("expected a trimmed and independently projected layout, got %+v", projected)
	}

	typedView := configmodel.ProjectDetailRelatedView{
		ID:   "published-results",
		Name: "交付记录",
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{
				ID:          "all-deliverables",
				Name:        "交付物",
				TypeID:      "deliverable",
				WorkflowIDs: []string{"review"},
				Filter:      &configmodel.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"},
			},
		},
		Columns: []configmodel.ProjectRelatedViewColumn{
			{Kind: "title"},
			{
				Kind:      "field",
				FieldKind: "text",
				ID:        "evidence",
				Name:      "证据",
				Mappings:  []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "all-deliverables", FieldID: "evidence"}},
			},
		},
	}
	source := projectDetailRelatedViews([]configmodel.ProjectDetailRelatedView{typedView}, "", nil)[0].Sources[0]
	sourceRaw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	if !source.ReadOnly || bytes.Contains(sourceRaw, []byte(`"typeId"`)) ||
		bytes.Contains(sourceRaw, []byte(`"filter"`)) || bytes.Contains(sourceRaw, []byte(`"workflowIds"`)) {
		t.Fatalf("detail form should advertise a read-only source and omit its definition: %s", sourceRaw)
	}
}

func TestCreateFormRoleAppearanceProjectsReadableGroupsAndDefaults(t *testing.T) {
	roles := []configmodel.ProjectRoleDefinition{{ID: "qa"}, {ID: "author"}}
	policies := map[string]configmodel.RoleAppearancePolicy{
		"qa": {Mode: roleAppearanceConditional, Groups: []configmodel.RoleAppearanceGroup{
			{Conditions: []configmodel.ProjectFormCondition{{FieldID: "flag", Equals: json.RawMessage("true")}}},
			{Conditions: []configmodel.ProjectFormCondition{{FieldID: "secret", Equals: json.RawMessage("false")}}},
		}},
	}
	form := workitembiz.RecordForm{RoleAppearancePolicies: policies, ConditionValues: map[string]json.RawMessage{}}
	populateCreateFormRoleAppearance(&form, roles, map[string]json.RawMessage{
		"flag": json.RawMessage("true"), "secret": json.RawMessage("false"),
	}, map[string]bool{"flag": true})
	if form.CanAssignRoles || !slices.EqualFunc(form.RoleDefinitions, roles, func(a, b configmodel.ProjectRoleDefinition) bool { return a.ID == b.ID }) {
		t.Fatalf("role catalog projection changed assignment access: %+v", form)
	}
	if len(form.RoleAppearancePolicies["qa"].Groups) != 1 || len(form.ConditionValues) != 1 || string(form.ConditionValues["flag"]) != "true" {
		t.Fatalf("expected only the readable group and its default: %+v", form)
	}
	if len(policies["qa"].Groups) != 2 {
		t.Fatal("projection removed groups from the source policy")
	}
}

func TestProjectRecordSchemaHidesOverallScheduleForUnreadableFields(t *testing.T) {
	release := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{
			ID:      "delivery",
			Key:     "delivery",
			Name:    "Delivery",
			RoleIDs: []string{"owner", "reviewer"},
			FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "window"},
				{FieldID: "minutes", ReadGroupIDs: []string{"schedule-readers"}},
			},
			OverallSchedule: &configmodel.WorkItemOverallSchedule{
				DateRangeFieldID: "window",
				EstimateFieldID:  "minutes",
				RoleIDs:          []string{"reviewer", "owner"},
			},
		}},
		Fields: []configmodel.ProjectField{
			{ID: "window", Key: "window", Name: "Window", Kind: "date_range"},
			{ID: "minutes", Key: "minutes", Name: "Minutes", Kind: "number"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "owner", Key: "owner", Name: "Owner"},
			{ID: "reviewer", Key: "reviewer", Name: "Reviewer"},
		},
	}
	types := []configmodel.Type{{
		ID:              "delivery",
		Key:             "delivery",
		Name:            "Delivery",
		OverallSchedule: release.Types[0].OverallSchedule,
		Fields: []configmodel.Field{
			{ID: "window", Key: "window", Name: "Window", Kind: "date_range"},
			{ID: "minutes", Key: "minutes", Name: "Minutes", Kind: "number", ReadGroupIDs: []string{"schedule-readers"}},
		},
	}}
	hidden := projectRecordSchema(1, types, nil, &release, false, nil)
	if hidden.Types[0].OverallSchedule != nil {
		t.Fatal("schema exposed an overall schedule pointing to a hidden field")
	}
	readable := projectRecordSchema(1, types, nil, &release, false, []string{"schedule-readers"})
	got := readable.Types[0].OverallSchedule
	if got == nil || got.DateRangeFieldID != "window" || got.EstimateFieldID != "minutes" || !slices.Equal(got.RoleIDs, []string{"reviewer", "owner"}) {
		t.Fatalf("unexpected readable overall schedule: %+v", got)
	}
}
