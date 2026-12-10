package configengine

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestProjectImportComponentDependenciesAndRewrite(t *testing.T) {
	limit := 5
	unlinked := false
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{{
			ID: "shared", Key: "work", Name: "Work",
			ReadGroupIDs: []string{"shared"},
			RoleIDs:      []string{"shared", "z-role"}, WorkflowIDs: []string{"shared", "node-workflow"}, DefaultWorkflowID: "shared",
			VisibilityRules: []WorkItemVisibilityRule{{ID: "managers", Name: "Managers", Match: "always",
				ManagersOf: []WorkItemManagerAudience{{Source: "role", RoleID: "shared", Scope: "chain"}, {Source: "creator", Scope: "direct"}}}},
			CreateFormID: "create", DetailFormID: "shared",
			DetailFormVariants: []ProjectDetailFormVariant{{FormID: "shared", RoleIDs: []string{"shared"}}},
			FieldBindings: []ProjectFieldBinding{{
				FieldID: "shared", DefaultValue: json.RawMessage(`"shared"`),
				ReadRoleIDs: []string{"shared", "z-role"}, WriteRoleIDs: []string{"shared", "z-role"},
				ReadGroupIDs: []string{"shared"}, WriteGroupIDs: []string{"shared"},
			}},
			ActionPolicy: &WorkItemActionPolicy{
				Create:       &WorkItemActionRule{GroupIDs: []string{"shared"}},
				Update:       &WorkItemActionRule{GroupIDs: []string{"shared"}, RoleIDs: []string{"shared"}},
				Transition:   &WorkItemActionRule{RoleIDs: []string{"shared"}},
				Archive:      &WorkItemActionRule{RoleIDs: []string{"shared"}},
				Restore:      &WorkItemActionRule{RoleIDs: []string{"shared"}},
				TeamWorkload: &WorkItemActionRule{GroupIDs: []string{"shared"}, RoleIDs: []string{"shared"}},
			},
		}, {
			ID: "task", Key: "task", Name: "Task", IsTask: true,
		}},
		Fields: []ProjectField{{
			ID: "shared", Key: "label", Name: "Label", Kind: "select", Options: []Option{{ID: "shared", Label: "Shared"}},
		}, {ID: "amount", Key: "amount", Name: "Amount", Kind: "number"}},
		Roles: []ProjectRoleDefinition{{ID: "shared", Key: "owner", Name: "Owner"}, {ID: "z-role", Key: "reviewer", Name: "Reviewer"}},
		Workflows: []ProjectWorkflow{{
			ID: "shared", Key: "status", Name: "Status", InitialStatusID: "shared",
			Statuses:    []WorkflowStatus{{ID: "shared", Name: "Open"}, {ID: "done", Name: "Done"}},
			Transitions: []ProjectWorkflowTransition{{From: "shared", To: "done", FormID: "transition", RoleIDs: []string{"shared"}}},
		}, {
			ID: "node-workflow", Key: "node-workflow", Name: "Node flow",
			NodeFlow: &ProjectNodeFlow{StartNodeID: "shared", Nodes: []ProjectWorkflowNode{
				{ID: "shared", FormID: "transition", AssigneeMode: NodeAssigneeModeRoleScope, RoleIDs: []string{"shared"}},
				{ID: "next", ReturnToNodeIDs: []string{"shared"}},
			}, Edges: []ProjectNodeEdge{
				{From: "shared", To: "next", Condition: &ProjectNodeCondition{FieldID: "shared", Equals: json.RawMessage(`"shared"`)}},
			}, ActivityDependencies: []ProjectNodeActivityDependency{
				{TargetNodeID: "next", PredecessorNodeID: "shared", Kind: taskDependencyFinishToFinish, ScheduleLinked: &unlinked},
			}, ScheduleRules: []ProjectNodeScheduleRule{
				{SourceNodeID: "shared", TargetNodeID: "next", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2},
			}},
		}},
		Forms: []ProjectForm{{
			ID: "create", Key: "create", Name: "Create", TypeID: "shared", Context: "create", RequiredRoleIDs: []string{"shared"},
		}, {
			ID: "shared", Key: "detail", Name: "Detail", TypeID: "shared", Context: "detail", Fields: []ProjectFormField{{
				FieldID: "amount", RequiredWhen: &ProjectFormCondition{FieldID: "shared", Equals: json.RawMessage(`"shared"`)},
			}},
		}, {ID: "transition", Key: "transition", Name: "Transition", TypeID: "shared", Context: "transition"}},
		Relations: []Relation{{
			ID: "shared", Name: "Examples", ReverseName: "Related to", SourceTypeID: "shared", TargetTypeID: "task",
			TargetFieldID: "shared", TargetOptionID: "shared", SourceMax: &limit, TargetMax: &limit,
		}},
		Rollups: []ProjectRollup{{
			ID: "shared", Name: "Total", SourceTypeID: "shared", FieldID: "amount", Operation: rollupSum,
			Path: []ProjectRollupHop{{RelationID: "shared", Direction: "forward"}, {Kind: "children", TypeID: "task"}},
		}},
	}
	components := projectImportComponents(config)
	byRef := make(map[ProjectTemplateImportReference]projectImportComponent, len(components))
	for _, component := range components {
		byRef[component.Ref] = component
	}
	key := func(kind string) ProjectTemplateImportReference {
		return ProjectTemplateImportReference{Kind: kind, ID: "shared"}
	}
	field, role, kind, form, flow, relation, rollup := key("field"), key("role"), key("type"), key("form"), key("workflow"), key("relation"), key("rollup")
	task := ProjectTemplateImportReference{Kind: "type", ID: "task"}
	secondRole := ProjectTemplateImportReference{Kind: "role", ID: "z-role"}
	amount := ProjectTemplateImportReference{Kind: "field", ID: "amount"}
	transition := ProjectTemplateImportReference{Kind: "form", ID: "transition"}
	creation := ProjectTemplateImportReference{Kind: "form", ID: "create"}
	nodeFlow := ProjectTemplateImportReference{Kind: "workflow", ID: "node-workflow"}
	for _, entry := range []struct {
		ref  ProjectTemplateImportReference
		want []ProjectTemplateImportReference
	}{
		{kind, []ProjectTemplateImportReference{role, secondRole, flow, nodeFlow, creation, form, field}},
		{field, nil},
		{role, nil},
		{flow, []ProjectTemplateImportReference{role, transition}},
		{nodeFlow, []ProjectTemplateImportReference{role, transition, field}},
		{creation, []ProjectTemplateImportReference{kind, role}},
		{form, []ProjectTemplateImportReference{kind, amount, field}},
		{relation, []ProjectTemplateImportReference{kind, task, field}},
		{rollup, []ProjectTemplateImportReference{kind, amount, relation, task}},
	} {
		component, ok := byRef[entry.ref]
		if !ok || !slices.Equal(component.Dependencies, entry.want) {
			t.Errorf("%+v dependencies = %+v, want %+v", entry.ref, component.Dependencies, entry.want)
		}
	}
	before, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	remap := map[ProjectTemplateImportReference]string{
		field: "new-field", role: "new-role", kind: "new-type", form: "new-form", flow: "new-workflow",
		relation: "new-relation", rollup: "new-rollup", task: "new-task", nodeFlow: "new-node-workflow",
		amount: "new-amount", transition: "new-transition", creation: "new-create", secondRole: "a-role",
	}
	var rewritten ProjectDefinition
	for _, component := range components {
		newKey := component.Key
		if newKey != "" {
			newKey = "copy-" + newKey
		}
		next := rewriteProjectImportComponent(component, remap, newKey, "Copy "+component.Name)
		if next.Ref.ID != remap[component.Ref] || next.Key != newKey || next.Name != "Copy "+component.Name {
			t.Fatalf("wrong final identity for %+v: %+v", component.Ref, next)
		}
		for _, dependency := range component.Dependencies {
			if !slices.Contains(next.Dependencies, ProjectTemplateImportReference{Kind: dependency.Kind, ID: remap[dependency]}) {
				t.Fatalf("missing mapped dependency for %+v: %+v", next.Ref, dependency)
			}
		}
		appendProjectImportComponent(&rewritten, next)
	}
	mappedType := rewritten.Types[0]
	if rule := mappedType.ActionPolicy.TeamWorkload; rule == nil || !slices.Equal(rule.RoleIDs, []string{"new-role"}) {
		t.Fatalf("team workload action did not retain its remapped role: %+v", rule)
	}
	if got := mappedType.VisibilityRules[0].ManagersOf; got[0].RoleID != "new-role" || got[1].RoleID != "" ||
		config.Types[0].VisibilityRules[0].ManagersOf[0].RoleID != "shared" {
		t.Fatalf("manager audience references were not isolated during template import: %+v", got)
	}
	binding := mappedType.FieldBindings[0]
	if mappedType.ID != "new-type" || mappedType.Key != "copy-work" ||
		mappedType.DefaultWorkflowID != "new-workflow" || mappedType.CreateFormID != "new-create" ||
		mappedType.DetailFormID != "new-form" || mappedType.DetailFormVariants[0].FormID != "new-form" ||
		mappedType.DetailFormVariants[0].RoleIDs[0] != "new-role" || !slices.Equal(mappedType.WorkflowIDs, []string{"new-workflow", "new-node-workflow"}) ||
		!slices.Equal(mappedType.RoleIDs, []string{"new-role", "a-role"}) || binding.FieldID != "new-field" ||
		!slices.Equal(binding.ReadRoleIDs, []string{"a-role", "new-role"}) || !slices.Equal(binding.WriteRoleIDs, []string{"a-role", "new-role"}) ||
		binding.ReadGroupIDs[0] != "shared" || binding.WriteGroupIDs[0] != "shared" || mappedType.ReadGroupIDs[0] != "shared" ||
		string(binding.DefaultValue) != `"shared"` {
		t.Fatalf("wrong type rewrite: %+v", mappedType)
	}
	for _, rule := range mappedType.ActionPolicy.Rules() {
		if len(rule.RoleIDs) > 0 && rule.RoleIDs[0] != "new-role" || len(rule.GroupIDs) > 0 && rule.GroupIDs[0] != "shared" {
			t.Fatalf("wrong action rule: %+v", rule)
		}
	}
	status, nodes := rewritten.Workflows[0], rewritten.Workflows[1].NodeFlow
	if status.InitialStatusID != "shared" || status.Transitions[0].From != "shared" ||
		status.Transitions[0].RoleIDs[0] != "new-role" || status.Transitions[0].FormID != "new-transition" ||
		nodes.StartNodeID != "shared" || nodes.Nodes[0].ID != "shared" || nodes.Nodes[0].FormID != "new-transition" ||
		nodes.Nodes[0].AssigneeMode != NodeAssigneeModeRoleScope || nodes.Nodes[0].RoleIDs[0] != "new-role" || nodes.Nodes[1].ReturnToNodeIDs[0] != "shared" ||
		nodes.Edges[0].From != "shared" || nodes.Edges[0].Condition.FieldID != "new-field" || string(nodes.Edges[0].Condition.Equals) != `"shared"` ||
		!reflect.DeepEqual(nodes.ActivityDependencies, config.Workflows[1].NodeFlow.ActivityDependencies) ||
		!slices.Equal(nodes.ScheduleRules, config.Workflows[1].NodeFlow.ScheduleRules) {
		t.Fatalf("wrong workflow rewrite: status=%+v; nodes=%+v", status, nodes)
	}
	relationValue, rollupValue := rewritten.Relations[0], rewritten.Rollups[0]
	if rewritten.Forms[0].RequiredRoleIDs[0] != "new-role" || rewritten.Forms[1].TypeID != "new-type" ||
		rewritten.Forms[1].Fields[0].FieldID != "new-amount" || rewritten.Forms[1].Fields[0].RequiredWhen.FieldID != "new-field" ||
		relationValue.ReverseName != "Related to" || relationValue.SourceTypeID != "new-type" || relationValue.TargetTypeID != "new-task" ||
		relationValue.TargetFieldID != "new-field" || relationValue.TargetOptionID != "shared" ||
		rollupValue.Path[0].RelationID != "new-relation" || rollupValue.Path[1].TypeID != "new-task" || rollupValue.FieldID != "new-amount" ||
		rollupValue.SourceTypeID != "new-type" || rewritten.Fields[0].Options[0].ID != "shared" {
		t.Fatalf("wrong form, relation, rollup or option rewrite: %+v", rewritten)
	}
	rewritten.Fields[0].Options[0].Label = "changed"
	rewritten.Types[0].FieldBindings[0].DefaultValue[0] = '0'
	rewritten.Types[0].ActionPolicy.Update.GroupIDs[0] = "changed"
	rewritten.Types[0].ReadGroupIDs[0] = "changed"
	nodes.Edges[0].Condition.Equals[0] = '0'
	nodes.Nodes[1].ReturnToNodeIDs[0] = "changed"
	nodes.ActivityDependencies[0].Kind = taskDependencyFinishToStart
	*nodes.ActivityDependencies[0].ScheduleLinked = true
	nodes.ScheduleRules[0].OffsetWorkdays++
	rewritten.Forms[1].Fields[0].RequiredWhen.Equals[0] = '0'
	*relationValue.SourceMax = 8
	rollupValue.Path[0].RelationID = "changed"
	after, err := json.Marshal(config)
	if err != nil || string(before) != string(after) {
		t.Fatalf("rewrite mutated source: %v\n%s\n%s", err, before, after)
	}
	if !reflect.DeepEqual(components, projectImportComponents(config)) {
		t.Fatal("rewriting and mutating new definitions altered component snapshots")
	}
}

func TestProjectImportRelatedViewNameTemplateFieldDependency(t *testing.T) {
	nameTemplate := []ProjectRelatedViewNamePart{{Text: "Review "}, {RecordTitle: true}, {FieldID: "review-stage"}}
	form := ProjectForm{ID: "detail", Key: "detail", Name: "Detail", TypeID: "work", Context: "detail",
		DetailLayout: &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{{ID: "work", Name: "Work",
			RelatedViews: []ProjectDetailRelatedView{{ID: "related", Name: "Related", NameTemplate: nameTemplate}},
		}}},
	}
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "review-stage"}
	targetField := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "imported-stage"}
	config := ProjectDefinition{Forms: []ProjectForm{form}}
	component := projectImportComponents(config)[0]
	if !slices.Contains(component.Dependencies, field) {
		t.Fatalf("a title-only field reference is missing from form dependencies: %+v", component.Dependencies)
	}
	imported := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{field: targetField.ID}, form.Key, form.Name)
	if !slices.Contains(imported.Dependencies, targetField) || slices.Contains(imported.Dependencies, field) {
		t.Fatalf("the title dependency was not remapped: %+v", imported.Dependencies)
	}
	rewritten := imported.Definition.(ProjectForm).DetailLayout.Tabs[0].RelatedViews[0].NameTemplate
	want := []ProjectRelatedViewNamePart{{Text: "Review "}, {RecordTitle: true}, {FieldID: targetField.ID}}
	if !slices.Equal(rewritten, want) {
		t.Fatalf("the imported title was not remapped: %+v", rewritten)
	}
	rewritten[0].Text = "Changed "
	if nameTemplate[0].Text != "Review " || nameTemplate[2].FieldID != field.ID {
		t.Fatalf("editing the imported title changed the original: %+v", nameTemplate)
	}
}
