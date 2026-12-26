package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestTemplateViewComponentRewritesNestedCriteria(t *testing.T) {
	definition := projectImportPlanFixture(t)
	formulaID, selectID := "delivery-total", "category"
	rollupID := definition.Rollups[0].ID
	definition.Fields = append(definition.Fields,
		ProjectField{ID: formulaID, Key: formulaID, Name: "交付物汇总", Kind: "formula",
			Formula: &FormulaDefinition{ResultKind: "number", Expression: FormulaExpression{Op: "rollup", RollupID: rollupID}}},
		ProjectField{ID: selectID, Key: selectID, Name: "类别", Kind: "select", Options: []Option{{ID: "normal", Label: "常规"}}},
	)
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		ProjectFieldBinding{FieldID: formulaID}, ProjectFieldBinding{FieldID: selectID})
	release := &definition
	viewRef := ProjectTemplateImportReference{Kind: projectTemplateComponentSharedView, ID: "criteria-view"}
	formulaRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: formulaID}
	selectRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: selectID}
	rollupRef := ProjectTemplateImportReference{Kind: projectDefinitionRollup, ID: rollupID}
	original := ProjectTemplateSharedView{SourceID: viewRef.ID, ViewInput: ViewInput{
		Name: "筛选交付物", Visibility: "shared", Mode: "list", TypeID: "request",
		FormulaSort: &RecordFormulaSort{FieldID: formulaID, Direction: "desc"},
		Filter: &RecordQueryFilter{All: []RecordQueryFilter{
			{FieldID: formulaID, Operator: "gt", Value: json.RawMessage("2")},
			{Any: []RecordQueryFilter{
				{FieldID: selectID, Operator: "eq", Value: json.RawMessage(`"normal"`)},
				{FieldID: "evidence", Operator: "is_set"},
			}},
		}},
	}}
	source := projectTemplateContents{definition: (*release), config: materializeProjectDefinition(*release), views: []ProjectTemplateSharedView{original}}
	target := projectTemplateContents{definition: ProjectDefinition{Revision: 1}}
	renames := []ProjectTemplateImportRename{
		{ProjectTemplateImportReference: formulaRef, TargetKey: "new-total", TargetName: "总交付数量"},
		{ProjectTemplateImportReference: selectRef, TargetKey: "delivery-category", TargetName: "交付类别"},
		{ProjectTemplateImportReference: rollupRef, TargetName: "交付数"},
	}
	merged, changes, err := planProjectTemplateImport(source, target, []ProjectTemplateImportReference{viewRef}, renames)
	if err != nil {
		t.Fatal(err)
	}
	byRef := indexProjectImportPlanItems(changes)
	for _, ref := range []ProjectTemplateImportReference{formulaRef, selectRef, {Kind: projectDefinitionField, ID: "evidence"}} {
		if !slices.Contains(byRef[viewRef].Dependencies, ref) {
			t.Fatalf("view import is missing a direct dependency %v: %+v", ref, byRef[viewRef])
		}
	}
	if !slices.Contains(byRef[formulaRef].Dependencies, rollupRef) || byRef[rollupRef].TargetID == rollupID {
		t.Fatalf("view import did not include a remapped transitive rollup: %+v", changes)
	}
	if len(merged.views) != 1 {
		t.Fatalf("expected one imported view, got %+v", merged.views)
	}
	imported := merged.views[0]
	if imported.FormulaSort.FieldID != byRef[formulaRef].TargetID || imported.FormulaSort.Direction != "desc" ||
		imported.Filter.All[0].FieldID != byRef[formulaRef].TargetID ||
		imported.Filter.All[1].Any[0].FieldID != byRef[selectRef].TargetID ||
		imported.Filter.All[1].Any[0].Operator != "eq" || string(imported.Filter.All[1].Any[0].Value) != `"normal"` {
		t.Fatalf("imported view lost criteria meaning: %+v", imported)
	}
	if err := validateProjectPublication(merged.definition); err != nil {
		t.Fatalf("imported definitions are invalid: %v", err)
	}
	if err := collectProjectTemplateSectionIssues(t.Context(), nil, "", "", merged, func(err error, location TemplatePublicationLocation) {
		t.Errorf("publication preview rejected the remapped view at %+v: %v", location, err)
	}); err != nil {
		t.Fatalf("publication preview could not check the remapped view: %v", err)
	}
	if err := merged.validate(); err != nil {
		t.Fatalf("remapped view is invalid: %v", err)
	}
	imported.Filter.All[1].Any[0].Value[1] = 'x'
	imported.FormulaSort.Direction = "asc"
	if original.Filter.All[0].FieldID != formulaID || original.Filter.All[1].Any[0].FieldID != selectID ||
		string(original.Filter.All[1].Any[0].Value) != `"normal"` || original.FormulaSort.Direction != "desc" {
		t.Fatal("component rewrite or validation altered the source view")
	}
}

func TestTemplateViewRejectsConcreteMemberFilter(t *testing.T) {
	catalog := ViewCatalog{Types: map[string]Type{
		"request": {ID: "request", Fields: []Field{{ID: "reviewer", Kind: "member"}, {ID: "team", Kind: "multi_member"}}},
	}}
	view := ProjectTemplateSharedView{SourceID: "view", ViewInput: ViewInput{
		Name: "团队检查", TypeID: "request", Visibility: "shared", Mode: "list",
	}}
	for _, comparison := range []RecordQueryFilter{
		{FieldID: "reviewer", Operator: "eq", Value: json.RawMessage(`"zhou"`)},
		{FieldID: "team", Operator: "contains", Value: json.RawMessage(`"zhou"`)},
		{FieldID: "team", Operator: "ne", Value: json.RawMessage(`["zhou"]`)},
		{FieldID: "team", Operator: "any_of", Value: json.RawMessage(`["zhou"]`), IncludeCurrentMember: true},
	} {
		view.Filter = &RecordQueryFilter{Any: []RecordQueryFilter{{FieldID: "reviewer", Operator: "is_empty"}, comparison}}
		var domain *Error
		err := validateProjectTemplateView(&view, catalog, map[string]ViewInput{})
		if !errors.As(err, &domain) || domain.Code != "invalid_template_shared_view" {
			t.Fatalf("template accepted literal member selector %+v: %v", comparison, err)
		}
	}
	view.Filter = &RecordQueryFilter{All: []RecordQueryFilter{
		{FieldID: "reviewer", Operator: "is_empty"}, {FieldID: "team", Operator: "is_set"},
		{FieldID: "team", Operator: "any_of", IncludeCurrentMember: true},
	}}
	if err := validateProjectTemplateView(&view, catalog, map[string]ViewInput{}); err != nil {
		t.Fatalf("template rejected member filters that name nobody: %v", err)
	}
}

func TestTemplateViewProjectionHidesProtectedFormulaDependencies(t *testing.T) {
	definition := projectImportPlanFixture(t)
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		ProjectFieldBinding{FieldID: "private-base", ReadRoleIDs: []string{"engineer"}},
		ProjectFieldBinding{FieldID: "intermediate"}, ProjectFieldBinding{FieldID: "local-score"}, ProjectFieldBinding{FieldID: "rollup-score"})
	definition.Types[1].RoleIDs = []string{"engineer"}
	definition.Types[1].FieldBindings = []ProjectFieldBinding{{FieldID: "private-base", ReadRoleIDs: []string{"engineer"}}}
	definition.Fields = append(definition.Fields, ProjectField{ID: "private-base", Key: "private-base", Name: "内部值", Kind: "number"})
	for _, formula := range []struct{ id, op, dependency string }{
		{"intermediate", "field", "private-base"},
		{"local-score", "field", "intermediate"},
		{"rollup-score", "rollup", "deliverable-count"},
	} {
		expr := FormulaExpression{Op: formula.op}
		if expr.Op == "field" {
			expr.FieldID = formula.dependency
		} else {
			expr.RollupID = formula.dependency
		}
		definition.Fields = append(definition.Fields, ProjectField{ID: formula.id, Kind: "formula",
			Formula: &FormulaDefinition{ResultKind: "number", Expression: expr}})
	}
	definition.Rollups[0].Operation, definition.Rollups[0].FieldID = "sum", "private-base"
	release := &definition
	config := materializeProjectDefinition(*release)
	config.Modules = []Module{{ID: "module", TypeID: "request", DefaultViewID: "hidden-aggregate"}}
	contents := projectTemplateContents{definition: (*release), config: config, views: []templateViewSnapshot{
		{SourceID: "public", ViewInput: ViewInput{TypeID: "request", Filter: &RecordQueryFilter{FieldID: "evidence", Operator: "is_set"}}},
		{SourceID: "hidden-local", ViewInput: ViewInput{TypeID: "request", FormulaSort: &RecordFormulaSort{FieldID: "local-score", Direction: "asc"}}},
		{SourceID: "hidden-aggregate", ViewInput: ViewInput{TypeID: "request",
			Filter: &RecordQueryFilter{FieldID: "rollup-score", Operator: "gt", Value: json.RawMessage("12345")}}},
	}}
	public, _, views := contents.preview(false)
	if len(views) != 1 || views[0].SourceID != "public" || public.Modules[0].DefaultViewID != "" {
		t.Fatalf("unprivileged template preview retained protected criteria or default view: %+v %+v", views, public.Modules)
	}
	admin, _, fullViews := contents.preview(true)
	if len(fullViews) != 3 || fullViews[2].Filter == nil || admin.Modules[0].DefaultViewID != "hidden-aggregate" {
		t.Fatalf("redaction changed the underlying template criteria: %+v %+v", fullViews, admin.Modules)
	}
}
