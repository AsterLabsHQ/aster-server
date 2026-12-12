package configengine

import (
	"slices"
	"testing"
)

func TestCrossSpaceFieldImportCopiesPortableSlotAndRewritesWorkflows(t *testing.T) {
	kind := ProjectWorkItemType{
		ID: "delivery", Key: "delivery", Name: "交付", WorkflowIDs: []string{"normal", "urgent"},
		CrossSpaceFields: []ProjectCrossSpaceFieldDefinition{{
			ID: "origin", Name: " 来源工作 ", Contexts: []string{"detail", "create"},
			RequiredOnCreate: true, WorkflowIDs: []string{"normal"},
		}},
	}
	if err := normalizeProjectCrossSpaceFields(kind.CrossSpaceFields); err != nil {
		t.Fatal(err)
	}
	var references []ProjectTemplateImportReference
	rewritten := rewriteProjectImportDefinition(kind, "imported", "imported", "导入交付", func(kind, id string) string {
		if id != "" {
			references = append(references, ProjectTemplateImportReference{Kind: kind, ID: id})
		}
		if kind == projectDefinitionWorkflow && id == "normal" {
			return "mapped-normal"
		}
		return id
	}).(ProjectWorkItemType)
	slot := rewritten.CrossSpaceFields[0]
	if slot.ID != "origin" || slot.Name != "来源工作" || !slot.RequiredOnCreate ||
		!slot.Applies("create", "mapped-normal") || !slot.Applies("detail", "mapped-normal") || slot.Applies("create", "urgent") ||
		!slices.Contains(references, ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "normal"}) {
		t.Fatalf("incorrect rewritten slot: %+v, references=%v", slot, references)
	}
	slot.Contexts[0], slot.WorkflowIDs[0] = "new-context", "new-flow"
	if !kind.CrossSpaceFields[0].Applies("create", "normal") {
		t.Fatal("rewritten field shares mutable definition slices with source")
	}

	kind.CrossSpaceFields[0].Contexts = []string{"detail"}
	if normalizeProjectCrossSpaceFields(kind.CrossSpaceFields) == nil {
		t.Fatal("a create-required slot cannot appear exclusively in details")
	}
}
