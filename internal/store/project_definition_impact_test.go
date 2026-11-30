package store

import (
	"maps"
	"slices"
	"testing"
)

func TestProjectDefinitionImpactTracksStableIDsAndDependents(t *testing.T) {
	previous := SpaceConfiguration{
		Types: []SpaceType{
			{ID: "review", WorkflowIDs: []string{"flow"}},
			{ID: "project"}, {ID: "asset"}, {ID: "task"}, {ID: "unrelated"},
		},
		Fields: []SpaceField{{ID: "risk", Name: "Risk"}, {ID: "unused", Name: "Old field"}},
		Workflows: []SpaceWorkflow{{ID: "flow", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{
			ID: "validate", ResourceID: "risk",
		}}}}},
		Forms:         []SpaceForm{{ID: "handoff", TypeID: "project", Fields: []SpaceFormField{{FieldID: "risk"}}}},
		Relations:     []Relation{{ID: "assets", Name: "Assets", SourceTypeID: "project", TargetTypeID: "asset"}},
		NodeResources: []SpaceNodeResource{{ID: "risk", Name: "Risk check", FormID: "handoff"}},
		TaskResources: []SpaceTaskResource{{ID: "prep", Name: "Prepare", TypeID: "task"}},
	}
	proposed := previous
	proposed.Fields = []SpaceField{{ID: "new", Name: "New field"}, {ID: "risk", Name: "Risk level"}}
	proposed.Relations = []Relation{{ID: "assets", Name: "Related assets", SourceTypeID: "project", TargetTypeID: "asset"}}
	proposed.NodeResources = []SpaceNodeResource{{ID: "risk", Name: "Risk confirmation", FormID: "handoff"}}
	proposed.TaskResources = []SpaceTaskResource{{ID: "prep", Name: "Prepare task", TypeID: "task"}}
	changes, types, resources := diffProjectDefinitions(previous, proposed, nil)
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
	previous := SpaceConfiguration{Revision: 1, Types: []SpaceType{{ID: "a"}, {ID: "b"}}}
	proposed := SpaceConfiguration{Revision: 2, Types: []SpaceType{{ID: "b"}, {ID: "a"}}}
	changes, types, resources := diffProjectDefinitions(previous, proposed, nil)
	if len(changes)+len(types)+len(resources) != 0 {
		t.Fatalf("catalog order or revision created changes: changes=%+v types=%v task resources=%v", changes, types, resources)
	}
}
