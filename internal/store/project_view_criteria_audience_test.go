package store

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestProjectViewCriteriaAudienceRequiresReadableFormulaAndRelationDependencies(t *testing.T) {
	rootType := ProjectWorkItemType{ID: "root"}
	childType := ProjectWorkItemType{ID: "child"}
	rel := Relation{ID: "rows", SourceTypeID: rootType.ID, TargetTypeID: childType.ID, TargetFieldID: "selector"}
	rollup := ProjectRollup{ID: "amounts", SourceTypeID: rootType.ID, Operation: rollupSum, FieldID: "amount",
		Path: []ProjectRollupHop{{RelationID: rel.ID}}}
	definition := ProjectDefinition{Types: []ProjectWorkItemType{rootType, childType}, Relations: []Relation{rel}, Rollups: []ProjectRollup{rollup}}
	criteria := func() configengine.ViewCatalog {
		return configengine.ViewCatalog{Definition: &definition, Types: map[string]Type{
			rootType.ID: {ID: rootType.ID, Fields: []Field{
				formulaTestField("outer", "number", FormulaExpression{Op: "field", FieldID: "score"}),
				formulaTestField("score", "number", FormulaExpression{Op: "rollup", RollupID: rollup.ID}),
			}},
			childType.ID: {ID: childType.ID, Fields: []Field{
				{ID: "selector", Kind: "select"}, {ID: "amount", Kind: "number"},
			}},
		}}
	}
	view := ViewInput{Visibility: "shared", TypeID: rootType.ID, CriteriaAudience: projectViewCriteriaReaders,
		Filter: &RecordQueryFilter{FieldID: "outer", Operator: "gt", Value: json.RawMessage("1")}}
	if err := criteria().ValidateCriteriaAudience(view); err != nil {
		t.Fatalf("fully readable local relation formula was refused: %v", err)
	}
	for _, test := range []struct {
		name string
		hide func(*Type)
	}{
		{"row audience", func(kind *Type) { kind.Visibility = "participants" }},
		{"relation selector", func(kind *Type) { kind.Fields[0].ReadRoleIDs = []string{"reviewer"} }},
		{"terminal value", func(kind *Type) { kind.Fields[1].ReadGroupIDs = []string{"finance"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := criteria()
			child := catalog.Types[childType.ID]
			test.hide(&child)
			catalog.Types[childType.ID] = child
			if code := formulaTestErrCode(catalog.ValidateCriteriaAudience(view)); code != "project_view_criteria_audience_conflict" {
				t.Fatalf("protected dependency was not rejected: %q", code)
			}
			admins := view
			admins.CriteriaAudience = projectViewCriteriaAdmins
			if err := catalog.ValidateCriteriaAudience(admins); err != nil {
				t.Fatalf("complete audience lost its protected criteria: %v", err)
			}
		})
	}
}

func TestProjectViewCriteriaEligibilityNarrowingRequiresDirectProjectAdministrator(t *testing.T) {
	public := ProjectDefinition{
		Fields: []ProjectField{{ID: "amount", Kind: "number"}},
		Types:  []ProjectWorkItemType{{ID: "request", FieldBindings: []ProjectFieldBinding{{FieldID: "amount"}}}},
	}
	restricted := public
	restricted.Types = []ProjectWorkItemType{{ID: "request", FieldBindings: []ProjectFieldBinding{
		{FieldID: "amount", ReadRoleIDs: []string{"approver"}},
	}}}
	for _, role := range []string{"", "editor"} {
		if code := formulaTestErrCode(configengine.RequireProjectViewCriteriaPolicyChange(role, &public, &restricted)); code != "project_admin_required" {
			t.Fatalf("configuration authority without the direct role %q could narrow criteria: %q", role, code)
		}
		if err := configengine.RequireProjectViewCriteriaPolicyChange(role, &restricted, &public); err != nil {
			t.Fatalf("widening was not allowed for the configuration role %q: %v", role, err)
		}
	}
	if err := configengine.RequireProjectViewCriteriaPolicyChange("admin", &public, &restricted); err != nil {
		t.Fatalf("direct project admin could not inspect conflicts for the proposed change: %v", err)
	}
}
