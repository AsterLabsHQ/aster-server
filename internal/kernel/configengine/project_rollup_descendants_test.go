package configengine

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

func TestNormalizeDescendantRollupHop(t *testing.T) {
	relationIDs := []string{"root-branch", "branch-leaf"}
	rollup := ProjectRollup{ID: "descendant-count", Name: "Descendants", SourceTypeID: "root", Operation: rollupCount,
		Path: []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: relationIDs}}}
	if err := normalizeProjectRollups([]ProjectRollup{rollup}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rollup.Path[0].RelationIDs, []string{"branch-leaf", "root-branch"}) ||
		!slices.Equal(relationIDs, []string{"root-branch", "branch-leaf"}) {
		t.Fatalf("normalization did not sort a copy of the selected relations: %+v", rollup.Path)
	}
	tooMany := make([]string, maxRollupRelations+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("relation-%d", i)
	}
	for _, hop := range []ProjectRollupHop{
		{Kind: rollupDescendantsHop},
		{Kind: rollupDescendantsHop, RelationIDs: []string{"root-branch", "root-branch"}},
		{Kind: rollupDescendantsHop, RelationIDs: []string{"bad identifier"}},
		{Kind: rollupDescendantsHop, RelationIDs: tooMany},
		{Kind: rollupDescendantsHop, RelationIDs: relationIDs, RelationID: "other"},
		{Kind: rollupDescendantsHop, RelationIDs: relationIDs, Direction: rollupReverse},
		{Kind: rollupDescendantsHop, RelationIDs: relationIDs, TypeID: "branch"},
		{Kind: rollupChildrenHop, RelationIDs: []string{}, TypeID: "task"},
		{RelationID: "root-branch", RelationIDs: relationIDs, Direction: rollupForward},
	} {
		rollup.Path = []ProjectRollupHop{hop}
		if code := formulaTestErrCode(normalizeProjectRollups([]ProjectRollup{rollup})); code != "invalid_project_rollup_path" {
			t.Errorf("invalid descendant relation selection %+v returned %q", hop, code)
		}
	}
}

func TestDescendantRollupTerminalTypesAndSumBinding(t *testing.T) {
	types := map[string]ProjectWorkItemType{
		"root": {ID: "root"}, "branch": {ID: "branch"}, "leaf": {ID: "leaf"},
		"other": {ID: "other"}, "result": {ID: "result"}, "task": {ID: "task", IsTask: true},
	}
	relations := map[string]Relation{
		"root-branch": {ID: "root-branch", SourceTypeID: "root", TargetTypeID: "branch", Hierarchy: true},
		"branch-leaf": {ID: "branch-leaf", SourceTypeID: "branch", TargetTypeID: "leaf", Hierarchy: true},
		"leaf-repeat": {ID: "leaf-repeat", SourceTypeID: "leaf", TargetTypeID: "leaf", Hierarchy: true},
		"leaf-root":   {ID: "leaf-root", SourceTypeID: "leaf", TargetTypeID: "root", Hierarchy: true},
		"other-leaf":  {ID: "other-leaf", SourceTypeID: "other", TargetTypeID: "leaf", Hierarchy: true},
		"result-leaf": {ID: "result-leaf", SourceTypeID: "result", TargetTypeID: "leaf"},
	}
	rollup := ProjectRollup{SourceTypeID: "root", Operation: rollupSum, FieldID: "amount",
		Path: []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: []string{"root-branch", "branch-leaf", "leaf-repeat"}}}}
	assertTerminals := func(definition ProjectRollup, want map[string]bool) {
		t.Helper()
		terminals, err := rollupTerminalTypes(definition, types, relations)
		if err != nil || !maps.Equal(terminals, want) {
			t.Fatalf("inferred terminals = %v, error = %v, want %v", terminals, err, want)
		}
	}
	assertTerminals(rollup, map[string]bool{"branch": true, "leaf": true})
	cycle := rollup
	cycle.Path = []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: []string{"root-branch", "branch-leaf", "leaf-root"}}}
	assertTerminals(cycle, map[string]bool{"root": true, "branch": true, "leaf": true})
	for _, next := range []struct {
		hop  ProjectRollupHop
		want string
	}{
		{ProjectRollupHop{RelationID: "result-leaf", Direction: rollupReverse}, "result"},
		{ProjectRollupHop{Kind: rollupChildrenHop, TypeID: "task"}, "task"},
		{ProjectRollupHop{Kind: rollupDescendantsHop, RelationIDs: []string{"leaf-root"}}, "root"},
	} {
		chain := rollup
		chain.Path = append(slices.Clone(rollup.Path), next.hop)
		assertTerminals(chain, map[string]bool{next.want: true})
	}
	fields := map[string]ProjectField{"amount": {ID: "amount", Kind: "number"}}
	bindings := map[string]map[string]bool{"branch": {"amount": true}}
	if code := formulaTestErrCode(validateProjectRollup(rollup, types, fields, bindings, relations)); code != "invalid_project_rollup_field" {
		t.Fatalf("sum with an unbound terminal field returned %q", code)
	}
	bindings["leaf"] = map[string]bool{"amount": true}
	if err := validateProjectRollup(rollup, types, fields, bindings, relations); err != nil {
		t.Fatalf("sum rejected a number bound to every terminal type: %v", err)
	}
	for _, invalidID := range []string{"other-leaf", "result-leaf", "unknown"} {
		invalid := rollup
		invalid.Path = []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: []string{"root-branch", invalidID}}}
		if _, err := rollupTerminalTypes(invalid, types, relations); formulaTestErrCode(err) != "invalid_project_rollup_path" {
			t.Errorf("relation %s returned %v", invalidID, err)
		}
	}
	types["leaf"] = ProjectWorkItemType{ID: "leaf", Disabled: true}
	if _, err := rollupTerminalTypes(rollup, types, relations); formulaTestErrCode(err) != "invalid_project_rollup_path" {
		t.Fatalf("disabled descendant type returned %v", err)
	}
}

func TestDescendantRollupTypeTraversalDepth(t *testing.T) {
	types := make(map[string]ProjectWorkItemType)
	relations := make(map[string]Relation)
	root := "type-0"
	types[root] = ProjectWorkItemType{ID: root}
	ids := make([]string, maxRecordHierarchyDepth+1)
	for i := range ids {
		source, target := fmt.Sprintf("type-%d", i), fmt.Sprintf("type-%d", i+1)
		types[target] = ProjectWorkItemType{ID: target}
		ids[i] = fmt.Sprintf("edge-%d", i)
		relations[ids[i]] = Relation{ID: ids[i], SourceTypeID: source, TargetTypeID: target, Hierarchy: true}
	}
	rollup := ProjectRollup{SourceTypeID: root,
		Path: []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: ids[:maxRecordHierarchyDepth]}}}
	terminals, err := rollupTerminalTypes(rollup, types, relations)
	if err != nil || len(terminals) != maxRecordHierarchyDepth || !terminals[fmt.Sprintf("type-%d", maxRecordHierarchyDepth)] {
		t.Fatalf("maximum-depth relation chain was rejected: %v, %v", terminals, err)
	}
	rollup.Path[0].RelationIDs = ids
	if _, err := rollupTerminalTypes(rollup, types, relations); formulaTestErrCode(err) != "invalid_project_rollup_path" {
		t.Fatalf("relation beyond the depth limit returned %v", err)
	}
}

func TestDescendantRollupCriteriaRequireEveryTerminalType(t *testing.T) {
	rollup := ProjectRollup{ID: "descendant-amount", SourceTypeID: "root", Operation: rollupSum, FieldID: "amount",
		Path: []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: []string{"root-branch", "branch-leaf"}}}}
	definition := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "root"}, {ID: "branch"}, {ID: "leaf"}},
		Relations: []Relation{
			{ID: "root-branch", SourceTypeID: "root", TargetTypeID: "branch", Hierarchy: true},
			{ID: "branch-leaf", SourceTypeID: "branch", TargetTypeID: "leaf", Hierarchy: true},
		},
		Rollups: []ProjectRollup{rollup},
	}
	amount := Field{ID: "amount", Kind: "number"}
	types := map[string]Type{
		"root":   {ID: "root"},
		"branch": {ID: "branch", Fields: []Field{amount}},
		"leaf":   {ID: "leaf", Fields: []Field{amount}},
	}
	fields := map[string]map[string]Field{"branch": {amount.ID: amount}, "leaf": {amount.ID: amount}}
	catalog := ViewCatalog{Definition: &definition, Types: types}
	ref := formulaRollupRef{ID: rollup.ID}
	if !catalog.SharedCriteriaRollups(rollup.SourceTypeID)[rollup.ID] || !templateViewRollupReadability(&definition, types, fields)(ref) {
		t.Fatal("a fully readable descendant rollup was rejected")
	}
	restricted := amount
	restricted.ReadGroupIDs = []string{"finance"}
	types["branch"] = Type{ID: "branch", Fields: []Field{restricted}}
	fields["branch"][amount.ID] = restricted
	if catalog.SharedCriteriaRollups(rollup.SourceTypeID)[rollup.ID] || templateViewRollupReadability(&definition, types, fields)(ref) {
		t.Fatal("one readable leaf made a protected branch's measure eligible for shared criteria")
	}
	types["branch"] = Type{ID: "branch", ReadGroupIDs: []string{"finance"}, Fields: []Field{amount}}
	fields["branch"][amount.ID] = amount
	if catalog.SharedCriteriaRollups(rollup.SourceTypeID)[rollup.ID] || templateViewRollupReadability(&definition, types, fields)(ref) {
		t.Fatal("a selected relation to a protected type silently disappeared from the rollup proof")
	}
}

func TestDescendantRollupTemplateImportRewritesRelationDependencies(t *testing.T) {
	definition := ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "root", Key: "root", Name: "Root"},
			{ID: "branch", Key: "branch", Name: "Branch"},
			{ID: "leaf", Key: "leaf", Name: "Leaf"},
		},
		Relations: []Relation{
			{ID: "root-branch", Name: "Branch", SourceTypeID: "root", TargetTypeID: "branch", Hierarchy: true},
			{ID: "branch-leaf", Name: "Leaf", SourceTypeID: "branch", TargetTypeID: "leaf", Hierarchy: true},
		},
		Rollups: []ProjectRollup{{ID: "descendant-count", Name: "Descendants", SourceTypeID: "root", Operation: rollupCount,
			Path: []ProjectRollupHop{{Kind: rollupDescendantsHop, RelationIDs: []string{"root-branch", "branch-leaf"}}}}},
	}
	sourceRef := ProjectTemplateImportReference{Kind: projectDefinitionRollup, ID: "descendant-count"}
	renames := []ProjectTemplateImportRename{
		{ProjectTemplateImportReference: ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "root-branch"}, TargetName: "Imported branch"},
		{ProjectTemplateImportReference: ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "branch-leaf"}, TargetName: "Imported leaf"},
	}
	_, imported, items, err := planTemplateImportComponents(projectImportComponents(definition), nil,
		[]ProjectTemplateImportReference{sourceRef}, renames)
	if err != nil || len(imported) != 6 || len(items) != 6 {
		t.Fatalf("import did not include the complete selected relation dependencies: %v, %v", items, err)
	}
	var copied ProjectDefinition
	for _, component := range imported {
		appendProjectImportComponent(&copied, component)
	}
	wantIDs := []string{renamedProjectImportID(renames[0]), renamedProjectImportID(renames[1])}
	slices.Sort(wantIDs)
	if len(copied.Rollups) != 1 || !slices.Equal(copied.Rollups[0].Path[0].RelationIDs, wantIDs) {
		t.Fatalf("import did not rewrite and canonicalize the selected relation IDs: %+v", copied.Rollups)
	}
	copied.Rollups[0].Path[0].RelationIDs[0] = "changed"
	if !slices.Equal(definition.Rollups[0].Path[0].RelationIDs, []string{"root-branch", "branch-leaf"}) {
		t.Fatal("import mutated the source relation list")
	}
}
