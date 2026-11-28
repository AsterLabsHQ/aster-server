package store

import (
	"slices"
	"testing"
)

func TestCrossSpaceFieldImportCopiesPortableSlotAndRewritesWorkflows(t *testing.T) {
	kind := SpaceType{
		ID: "delivery", Key: "delivery", Name: "交付", WorkflowIDs: []string{"normal", "urgent"},
		CrossSpaceFields: []SpaceCrossSpaceField{{
			ID: "origin", Name: " 来源工作 ", Contexts: []string{"detail", "create"},
			RequiredOnCreate: true, WorkflowIDs: []string{"normal"},
		}},
	}
	if err := normalizeSpaceCrossSpaceFields(kind.CrossSpaceFields); err != nil {
		t.Fatal(err)
	}
	var references []SpaceDefinitionRef
	rewritten := rewriteSpaceImportDefinition(kind, "imported", "imported", "导入交付", func(kind, id string) string {
		if id != "" {
			references = append(references, SpaceDefinitionRef{Kind: kind, ID: id})
		}
		if kind == spaceDefinitionWorkflow && id == "normal" {
			return "mapped-normal"
		}
		return id
	}).(SpaceType)
	slot := rewritten.CrossSpaceFields[0]
	if slot.ID != "origin" || slot.Name != "来源工作" || !slot.RequiredOnCreate ||
		!slot.applies("create", "mapped-normal") || !slot.applies("detail", "mapped-normal") || slot.applies("create", "urgent") ||
		!slices.Contains(references, SpaceDefinitionRef{Kind: spaceDefinitionWorkflow, ID: "normal"}) {
		t.Fatalf("incorrect rewritten slot: %+v, references=%v", slot, references)
	}
	slot.Contexts[0], slot.WorkflowIDs[0] = "new-context", "new-flow"
	if !kind.CrossSpaceFields[0].applies("create", "normal") {
		t.Fatal("rewritten field shares mutable definition slices with source")
	}

	kind.CrossSpaceFields[0].Contexts = []string{"detail"}
	if normalizeSpaceCrossSpaceFields(kind.CrossSpaceFields) == nil {
		t.Fatal("a create-required slot cannot appear exclusively in details")
	}
}
