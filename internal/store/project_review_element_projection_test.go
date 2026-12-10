package store

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/definitionkit/configmodel"
)

func TestReviewElementLibraryRedaction(t *testing.T) {
	bundle := configmodel.TemplateBundle{Definition: ProjectDefinition{
		ReviewElements: []ProjectReviewElementDefinition{{
			Key: "checklist", TargetTypeID: "review", Title: "Restricted checklist",
			Values: map[string]json.RawMessage{"protected": json.RawMessage(`"private preset"`)},
		}},
		NodeResources: []ProjectNodeResource{{ID: "resource", PlanDeliverables: &ProjectPlanDeliverables{
			Generate: []ProjectPlanDeliverableGeneration{{ID: "resource-binding", ElementKey: "checklist"}},
		}}},
		Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{
			ID: "node", ResourceID: "resource", PlanDeliverables: &ProjectPlanDeliverables{
				Generate: []ProjectPlanDeliverableGeneration{{ID: "workflow-binding", ElementKey: "checklist"}},
			},
		}}}}},
	}}
	_, restricted, _ := configengine.RedactTemplatePreview(false, bundle)
	node := restricted.Workflows[0].NodeFlow.Nodes[0]
	if len(restricted.ReviewElements) != 0 || len(restricted.NodeResources) != 0 || node.ResourceID != "" || node.PlanDeliverables != nil {
		t.Fatalf("restricted definition exposed its review element setup: %+v", restricted)
	}
	_, authoring, _ := configengine.RedactTemplatePreview(true, bundle)
	if len(authoring.ReviewElements) != 1 || len(authoring.NodeResources) != 1 ||
		authoring.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].ElementKey != "checklist" {
		t.Fatalf("redaction changed the source definition: %+v", authoring)
	}
}
