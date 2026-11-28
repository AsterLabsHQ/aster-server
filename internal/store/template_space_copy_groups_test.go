package store

import (
	"context"
	"slices"
	"testing"
)

func TestTemplateSpaceCopyGroupReferences(t *testing.T) {
	sourceIDs := []string{"b", "a", "c"}
	actionRule := &WorkItemActionRule{GroupIDs: sourceIDs, Creator: true}
	source := projectTemplateContents{
		release: &SpaceRelease{Configuration: SpaceConfiguration{Types: []SpaceType{{
			ReadGroupIDs:  sourceIDs,
			FieldBindings: []SpaceFieldBinding{{ReadGroupIDs: sourceIDs, WriteGroupIDs: sourceIDs}},
			ActionPolicy: &WorkItemActionPolicy{
				Create: actionRule, Update: actionRule, Transition: actionRule, Archive: actionRule, Restore: actionRule,
				BatchUpdate: actionRule, Export: actionRule, TeamWorkload: actionRule, Delete: actionRule, Recover: actionRule,
			},
		}}}},
		config: ProjectConfig{Modules: []Module{{VisibleGroupIDs: sourceIDs}}},
	}
	wantSourceIDs := slices.Clone(sourceIDs)
	candidate := source
	references := copyTemplateSpaceGroupReferences(&candidate)
	if len(references) != 14 {
		t.Fatalf("copied %d group selectors, want 14", len(references))
	}
	mapping := map[string]string{"a": "z", "b": "z", "c": "a"}
	for _, ids := range references {
		*ids = remappedTemplateSpaceGroupIDs(*ids, mapping)
		if !slices.Equal(*ids, []string{"a", "z"}) {
			t.Fatalf("mapped group IDs = %v", *ids)
		}
	}
	sourceType := source.release.Configuration.Types[0]
	sourceField := sourceType.FieldBindings[0]
	originals := [][]string{sourceType.ReadGroupIDs, sourceField.ReadGroupIDs, sourceField.WriteGroupIDs, source.config.Modules[0].VisibleGroupIDs}
	for _, rule := range sourceType.ActionPolicy.rules() {
		originals = append(originals, rule.GroupIDs)
	}
	for _, ids := range originals {
		if !slices.Equal(ids, wantSourceIDs) {
			t.Fatalf("source group IDs changed to %v", ids)
		}
	}
	for _, rule := range candidate.release.Configuration.Types[0].ActionPolicy.rules() {
		if !rule.Creator || !slices.Equal(rule.GroupIDs, []string{"a", "z"}) {
			t.Fatalf("remap discarded an action selector: %+v", rule)
		}
	}
}

func TestTemplateSpaceCopyValidatesMappingsBeforeLookup(t *testing.T) {
	contents := projectTemplateContents{
		release: &SpaceRelease{Configuration: SpaceConfiguration{
			Types: []SpaceType{{ReadGroupIDs: []string{"group_a"}}},
		}},
	}
	for _, mapping := range []map[string]string{{"unreferenced": "group_a"}, {"group_a": ""}} {
		_, err := remapTemplateSpaceCopyGroups(context.Background(), nil, "tenant", "source", &contents, mapping, false)
		if got, ok := err.(*Error); !ok || got.Code != "invalid_template_group_mapping" {
			t.Fatalf("invalid mapping %v returned %v", mapping, err)
		}
	}
}
