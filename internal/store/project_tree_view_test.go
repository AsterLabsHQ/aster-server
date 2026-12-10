package store

import (
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestProjectTreeViewNormalizesSparseChildLevels(t *testing.T) {
	settings := &ProjectTreeViewSettings{TreeID: "delivery", Depth: 3, RootSort: recordQueryTitleAsc,
		Levels: []ProjectTreeViewLevel{{Level: 3, Sort: recordQueryCreatedDesc}, {Level: 2}}}
	normalized, err := configengine.NormalizeProjectTreeViewSettings(settings, nil)
	if err != nil || normalized.Levels[0].Level != 2 || settings.Levels[0].Level != 3 {
		t.Fatalf("normalization should sort an independent copy of the configured levels: %+v, %v", normalized, err)
	}
	for _, levels := range [][]ProjectTreeViewLevel{
		{{Level: 1}},
		{{Level: 4}},
		{{Level: 2}, {Level: 2}},
		{{Level: 2, Sort: "unknown"}},
		{{Level: 2, Sort: recordQueryTitleAsc, FormulaSort: &RecordFormulaSort{FieldID: "amount", Direction: "asc"}}},
	} {
		candidate := *settings
		candidate.Levels = levels
		if _, err := configengine.NormalizeProjectTreeViewSettings(&candidate, nil); err == nil {
			t.Errorf("invalid child-level settings were accepted: %+v", levels)
		}
	}
	if _, err := configengine.NormalizeProjectTreeViewSettings(settings, &RecordFormulaSort{FieldID: "amount", Direction: "asc"}); err == nil {
		t.Fatal("root sort and formula sort cannot be combined")
	}
}

func TestProjectTreeViewTemplateImportRewritesLayerReferences(t *testing.T) {
	columns := []string{"__status", "amount"}
	view := ProjectTemplateSharedView{SourceID: "delivery-view", ViewInput: ViewInput{TypeID: "issue", Mode: projectViewModeTree,
		Tree: &ProjectTreeViewSettings{TreeID: "delivery", Depth: 2, Levels: []ProjectTreeViewLevel{
			{Level: 2, Columns: &columns, FormulaSort: &RecordFormulaSort{FieldID: "amount", Direction: "asc"},
				Filter: &RecordQueryFilter{FieldID: "amount", Operator: "gt", Value: json.RawMessage("1")}},
		}}}}
	ref := ProjectTemplateImportReference{Kind: projectTemplateComponentSharedView, ID: view.SourceID}
	component := projectImportComponent{Ref: ref, Definition: view}
	treeRef := ProjectTemplateImportReference{Kind: projectDefinitionHierarchyTree, ID: "delivery"}
	fieldRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "amount"}
	imported := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{treeRef: "local-tree", fieldRef: "local-amount"}, "", "Tree")
	if !slices.Contains(imported.Dependencies, ProjectTemplateImportReference{Kind: projectDefinitionHierarchyTree, ID: "local-tree"}) ||
		!slices.Contains(imported.Dependencies, ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "local-amount"}) {
		t.Fatalf("import is missing the configured tree or field dependency: %+v", imported.Dependencies)
	}
	got := imported.Definition.(ProjectTemplateSharedView)
	level := got.Tree.Levels[0]
	if got.Tree.TreeID != "local-tree" || level.Filter.FieldID != "local-amount" || level.FormulaSort.FieldID != "local-amount" ||
		!slices.Equal(*level.Columns, []string{"__status", "local-amount"}) {
		t.Fatalf("import did not rewrite child-layer type references: %+v", got.Tree)
	}
	(*level.Columns)[1] = "edited"
	if view.Tree.TreeID != "delivery" || !slices.Equal(columns, []string{"__status", "amount"}) {
		t.Fatal("import mutated source settings")
	}
}
