package configengine

import (
	"slices"
	"testing"
)

func TestSprintConfig(t *testing.T) {
	definition := sampleSprintDefinition()
	cfg := BuildSprintConfig(definition)
	if cfg.Empty() || !cfg.HasType("iteration") || !slices.Equal(cfg.TypeIDs(), []string{"iteration"}) {
		t.Fatalf("sprint types = %v", cfg.TypeIDs())
	}
	source, target := cfg.SplitRelations("iteration")
	if !slices.Equal(source, []string{"iter_req"}) || !slices.Equal(target, []string{"bug_iter"}) {
		t.Fatalf("sprint relations = %v, %v", source, target)
	}
	for itemType, want := range map[string]SprintRelation{
		"requirement": {ID: "iter_req", SprintIsSource: true},
		"bug":         {ID: "bug_iter"},
	} {
		byType, hasType := cfg.ItemRelation(itemType)
		byID, hasID := cfg.Relation(want.ID)
		if !hasType || !hasID || byType != want || byID != want {
			t.Fatalf("relations for %s = %+v, %+v", itemType, byType, byID)
		}
	}
	definition.Relations = definition.Relations[:1]
	definition.Relations[0].TargetMax = nil
	if cfg := BuildSprintConfig(definition); !cfg.Empty() || cfg.HasType("iteration") {
		t.Fatal("missing and non-exclusive links must not define a sprint")
	}
}
