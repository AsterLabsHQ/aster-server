package configengine

import (
	"maps"
	"slices"
	"testing"
)

func TestProjectDefinitionImpactTracksStableIDsAndDependents(t *testing.T) {
	previous := ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "review", WorkflowIDs: []string{"flow"}},
			{ID: "project"}, {ID: "asset"}, {ID: "task"}, {ID: "unrelated"},
		},
		Fields: []ProjectField{{ID: "risk", Name: "Risk"}, {ID: "unused", Name: "Old field"}},
		Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{
			ID: "validate", ResourceID: "risk",
		}}}}},
		Forms:         []ProjectForm{{ID: "handoff", TypeID: "project", Fields: []ProjectFormField{{FieldID: "risk"}}}},
		Relations:     []Relation{{ID: "assets", Name: "Assets", SourceTypeID: "project", TargetTypeID: "asset"}},
		NodeResources: []ProjectNodeResource{{ID: "risk", Name: "Risk check", FormID: "handoff"}},
		TaskResources: []ProjectTaskResource{{ID: "prep", Name: "Prepare", TypeID: "task"}},
	}
	proposed := previous
	proposed.Fields = []ProjectField{{ID: "new", Name: "New field"}, {ID: "risk", Name: "Risk level"}}
	proposed.Relations = []Relation{{ID: "assets", Name: "Related assets", SourceTypeID: "project", TargetTypeID: "asset"}}
	proposed.NodeResources = []ProjectNodeResource{{ID: "risk", Name: "Risk confirmation", FormID: "handoff"}}
	proposed.TaskResources = []ProjectTaskResource{{ID: "prep", Name: "Prepare task", TypeID: "task"}}
	changes, types, resources := diffProjectDefinitions(previous, proposed)
	want := []ProjectDefinitionPublishChange{
		{Kind: "field", ID: "new", Name: "New field", Action: "added"},
		{Kind: "field", ID: "risk", Name: "Risk level", Action: "updated"},
		{Kind: "field", ID: "unused", Name: "Old field", Action: "removed"},
		{Kind: "node_resource", ID: "risk", Name: "Risk confirmation", Action: "updated"},
		{Kind: "relation", ID: "assets", Name: "Related assets", Action: "updated"},
		{Kind: "task_resource", ID: "prep", Name: "Prepare task", Action: "updated"},
	}
	if !slices.Equal(changes, want) || !maps.Equal(types, map[string]bool{"review": true, "project": true, "asset": true, "task": true}) ||
		!maps.Equal(resources, map[string]bool{"prep": true}) {
		t.Fatalf("unexpected definition impact: changes=%+v types=%v task resources=%v", changes, types, resources)
	}
}

func TestProjectDefinitionImpactIgnoresRevisionAndCatalogOrder(t *testing.T) {
	previous := ProjectDefinition{Revision: 1, Types: []ProjectWorkItemType{{ID: "a"}, {ID: "b"}}}
	proposed := ProjectDefinition{Revision: 2, Types: []ProjectWorkItemType{{ID: "b"}, {ID: "a"}}}
	changes, types, resources := diffProjectDefinitions(previous, proposed)
	if len(changes)+len(types)+len(resources) != 0 {
		t.Fatalf("catalog order or revision created changes: changes=%+v types=%v task resources=%v", changes, types, resources)
	}
}
