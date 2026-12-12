package configengine

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

func TestMergeTemplateUpgradeDefinitionConflicts(t *testing.T) {
	makeContents := func(name string, restricted bool, retainedField bool) projectTemplateContents {
		config := ProjectDefinition{
			Types: []ProjectWorkItemType{{ID: "issue", Name: "Issue", FieldBindings: []ProjectFieldBinding{{FieldID: "severity"}}}},
			Workflows: []ProjectWorkflow{{ID: "lifecycle", NodeFlow: &ProjectNodeFlow{
				Nodes: []ProjectWorkflowNode{
					{ID: "review", Name: name, Restricted: restricted},
					{ID: "finish", Name: "Finish"},
				},
			}}},
			Fields: []ProjectField{{ID: "severity", Name: "Severity", Kind: "select",
				Options: []Option{{ID: "critical", Label: "Critical"}, {ID: "major", Label: "Major"}}}},
		}
		if retainedField {
			config.Fields = append(config.Fields, ProjectField{ID: "legacy", Name: "Previously used field", Kind: "text"})
			config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, ProjectFieldBinding{FieldID: "legacy"})
		}
		return projectTemplateContentsFor(config, nil, nil, nil, nil, nil)
	}
	base := makeContents("Review", false, true)
	local := makeContents("Project review", false, true)
	incoming := makeContents("Template review", true, false)
	local.definition.Fields[0].Options[0].Label = "Project critical"
	incoming.definition.Fields[0].Options[1].Label = "Template major"
	incoming.definition.Workflows[0].NodeFlow.Nodes[1].Milestone = true
	snapshot, err := local.snapshot()
	if err != nil {
		t.Fatal(err)
	}

	const nodeID = "definition.workflows/lifecycle/nodeFlow/nodes/review"
	const fieldID = "definition.fields/legacy"
	const bindingID = "definition.types/issue/fieldBindings/legacy"
	protection := map[string]bool{fieldID: true, bindingID: true}
	merged, changes, err := mergeTemplateUpgradeContents(base, local, incoming, nil, protection)
	if err != nil {
		t.Fatal(err)
	}
	byID := indexBy(changes, func(change ProjectTemplateUpgradeChange) string { return change.ID })
	if conflict := byID[nodeID]; conflict.Action != "conflict" || conflict.Resolution != "" || !slices.Equal(conflict.Fields, []string{"name"}) {
		t.Fatalf("node conflict: %+v", conflict)
	}
	if protected := byID[fieldID]; protected.Action != "preserve" || !protected.Protected || protected.Resolution != "project" {
		t.Fatalf("in-use deletion: %+v", protected)
	}
	if protected := byID[bindingID]; protected.Action != "preserve" || !protected.Protected || len(merged.definition.Types[0].FieldBindings) != 2 {
		t.Fatalf("in-use type binding was not retained: %+v", protected)
	}
	if options := merged.definition.Fields[0].Options; options[0].Label != "Project critical" || options[1].Label != "Template major" {
		t.Fatalf("independent options did not merge: %+v", options)
	}
	if nodes := merged.definition.Workflows[0].NodeFlow.Nodes; nodes[0].Name != "Project review" || !nodes[0].Restricted || !nodes[1].Milestone {
		t.Fatalf("unresolved name must preserve local choice without dropping template-only edits: %+v", nodes)
	}

	resolved, changes, err := mergeTemplateUpgradeContents(base, local, incoming, map[string]string{nodeID: "template"}, protection)
	if err != nil {
		t.Fatal(err)
	}
	byID = indexBy(changes, func(change ProjectTemplateUpgradeChange) string { return change.ID })
	if resolved.definition.Workflows[0].NodeFlow.Nodes[0].Name != "Template review" || byID[nodeID].Resolution != "template" {
		t.Fatalf("explicit template resolution was not applied: %+v", byID[nodeID])
	}
	resolved.definition.Workflows[0].NodeFlow.Nodes[0].Name = "Changed after merging"
	afterMerge, err := local.snapshot()
	if err != nil || !bytes.Equal(snapshot, afterMerge) {
		t.Fatalf("merge mutated the target input: %v", err)
	}

	_, _, err = mergeTemplateUpgradeContents(base, local, incoming, map[string]string{fieldID: "template"}, protection)
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "template_upgrade_item_in_use" {
		t.Fatalf("unexpected protected-deletion result: %v", err)
	}
	_, _, err = mergeTemplateUpgradeContents(base, local, incoming, map[string]string{"obsolete": "project"}, protection)
	if !errors.As(err, &problem) || problem.Code != "invalid_template_upgrade_resolution" {
		t.Fatalf("obsolete resolution was accepted: %v", err)
	}
}

func TestMergeTemplateUpgradeOrderAndContent(t *testing.T) {
	makeContents := func(ids ...string) projectTemplateContents {
		var modules []Module
		for _, id := range ids {
			modules = append(modules, Module{ID: id, Name: id})
		}
		return projectTemplateContentsFor(ProjectDefinition{}, modules, nil, nil, nil, nil)
	}
	base := makeContents("a", "b", "c")
	local := makeContents("b", "a", "local", "c")
	incoming := makeContents("a", "c", "incoming", "b")
	base.views = []ProjectTemplateSharedView{{SourceID: "view", ViewInput: ViewInput{Name: "Base view"}}}
	fixed := []string{"record"}
	local.views = []ProjectTemplateSharedView{
		{SourceID: "view", ViewInput: ViewInput{Name: "Project view"}},
		{SourceID: "local-view", ViewInput: ViewInput{Name: "Fixed scope view", RecordIDs: &fixed}},
	}
	incoming.views = []ProjectTemplateSharedView{{SourceID: "view", ViewInput: ViewInput{Name: "Base view", Descending: true}}}
	incoming.config.RecordNumberSeries = []RecordNumberSeries{{ID: "issues", Prefix: "ISS", TypeIDs: []string{"issue"}}}

	const orderID = "modules/@order"
	result, changes, err := mergeTemplateUpgradeContents(base, local, incoming, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	byID := indexBy(changes, func(change ProjectTemplateUpgradeChange) string { return change.ID })
	if order := byID[orderID]; order.Action != "conflict" || order.Resolution != "" {
		t.Fatalf("module order should need a decision: %+v", order)
	}
	moduleIDs := func(modules []Module) []string {
		ids := make([]string, 0, len(modules))
		for _, module := range modules {
			ids = append(ids, module.ID)
		}
		return ids
	}
	if actual := moduleIDs(result.config.Modules); !slices.Equal(actual, []string{"b", "a", "local", "c", "incoming"}) {
		t.Fatalf("local order and both additions were not preserved: %v", actual)
	}
	if len(result.config.RecordNumberSeries) != 1 || result.config.RecordNumberSeries[0].ID != "issues" {
		t.Fatalf("number series not copied: %+v", result.config.RecordNumberSeries)
	}
	if len(result.views) != 2 || result.views[0].Name != "Project view" || !result.views[0].Descending {
		t.Fatalf("non-conflicting portable view settings not merged: %+v", result.views)
	}
	if result.views[1].RecordIDs == nil || !slices.Equal(*result.views[1].RecordIDs, fixed) {
		t.Fatalf("local fixed-scope view was not preserved: %+v", result.views[1])
	}
	result, _, err = mergeTemplateUpgradeContents(base, local, incoming, map[string]string{orderID: "template"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if actual := moduleIDs(result.config.Modules); !slices.Equal(actual, []string{"a", "local", "c", "incoming", "b"}) {
		t.Fatalf("template order and both additions were not preserved: %v", actual)
	}
}
