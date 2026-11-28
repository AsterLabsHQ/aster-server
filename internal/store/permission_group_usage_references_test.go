package store

import (
	"slices"
	"testing"
)

func TestPermissionGroupUsageReferenceExtraction(t *testing.T) {
	const groupID = "used-group"
	groups := []string{groupID}
	action := &WorkItemActionRule{GroupIDs: groups}
	definition := SpaceConfiguration{
		Types: []SpaceType{{
			ID: "delivery", Name: "交付项", ReadGroupIDs: groups,
			VisibilityRules: []WorkItemVisibilityRule{{ID: "view-delivery", Name: "查看交付项", GroupIDs: groups}},
			FieldBindings: []SpaceFieldBinding{
				{FieldID: "cost", ReadGroupIDs: groups, WriteGroupIDs: groups},
				{FieldID: "unrelated", ReadGroupIDs: []string{"other-group"}},
			},
			ActionPolicy: &WorkItemActionPolicy{Create: action, Update: action, BatchUpdate: action, Export: action,
				Transition: action, Archive: action, Restore: action, Delete: action, Recover: action, TeamWorkload: action},
		}},
		Fields: []SpaceField{{ID: "cost", Name: "成本", Kind: "number"}, {ID: "unrelated", Name: "其他字段", Kind: "text"}},
	}
	modules := []Module{{ID: "work", TypeID: "delivery", Name: "工作台", VisibleGroupIDs: groups}}
	fromDefinition := permissionGroupUsageCollector{groupID: groupID}
	fromDefinition.addDefinition(definition, modules)
	fromProject := permissionGroupUsageCollector{groupID: groupID}
	project := materializeProjectRelease(SpaceRelease{Configuration: definition})
	fromProject.addProjectConfig(project.Types, modules)
	if !slices.Equal(fromDefinition.references, fromProject.references) {
		t.Fatalf("saved and materialized references differ: %+v / %+v", fromDefinition.references, fromProject.references)
	}
	permissions := make([]string, 0, len(fromProject.references))
	for _, reference := range fromProject.references {
		permissions = append(permissions, reference.Permission)
		if reference.TypeID != "delivery" || reference.TypeName != "交付项" {
			t.Fatalf("missing work item type on %+v", reference)
		}
	}
	slices.Sort(permissions)
	expected := []string{"archive", "batch_update", "conditional_row_visibility", "create", "delete", "export", "field_read", "field_write",
		"module_visibility", "recover", "restore", "team_workload", "transition", "type_read", "update"}
	if !slices.Equal(permissions, expected) {
		t.Fatalf("got permissions %v, want %v", permissions, expected)
	}

	// Incomplete saved drafts can keep a field binding without its label.
	definition.Fields = nil
	fromDraft := permissionGroupUsageCollector{groupID: groupID}
	fromDraft.addDefinition(definition, nil)
	fieldReferences := 0
	for _, reference := range fromDraft.references {
		if reference.TargetKind != "field" {
			continue
		}
		fieldReferences++
		if reference.TargetID != "cost" || reference.TargetName != "cost" {
			t.Fatalf("unresolved field lost its stable target: %+v", reference)
		}
	}
	if fieldReferences != 2 {
		t.Fatalf("unresolved field must retain both read and write references, got %d", fieldReferences)
	}
}
