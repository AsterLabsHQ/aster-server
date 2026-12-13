package configengine

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestTaskTemplateNodeDependenciesPublication(t *testing.T) {
	definition := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "parent", WorkflowIDs: []string{"delivery", "status-only"}}, {ID: "task", IsTask: true}},
		Workflows: []ProjectWorkflow{{ID: "delivery", NodeFlow: &ProjectNodeFlow{
			StartNodeID: "start",
			Nodes:       []ProjectWorkflowNode{{ID: "start"}, {ID: "audit"}, {ID: "supervise"}, {ID: "ship"}},
			Edges:       []ProjectNodeEdge{{From: "start", To: "audit"}, {From: "audit", To: "supervise"}, {From: "start", To: "ship"}},
			ActivityDependencies: []ProjectNodeActivityDependency{{
				TargetNodeID: "ship", PredecessorNodeID: "supervise", Kind: taskDependencyFinishToFinish,
			}},
		}}, {ID: "unbound", NodeFlow: &ProjectNodeFlow{}}, {ID: "status-only"}},
	}
	base := TaskTemplate{ID: "pack", Name: "交付工序", ParentTypeID: "parent", ParentWorkflowID: "delivery",
		Items: []TaskTemplateItem{
			{ID: "audit", Title: "准备资料", TypeID: "task"},
			{ID: "signed", Title: "登记凭证", TypeID: "task", DependsOn: []string{"audit"}},
		},
	}
	taskBeforeStart := TaskTemplateNodeDependency{
		TaskItemID: "audit", NodeID: "start", Direction: taskTemplateTaskBeforeNode, Kind: taskDependencyFinishToStart,
	}
	nodeBeforeSigned := TaskTemplateNodeDependency{
		TaskItemID: "signed", NodeID: "ship", Direction: taskTemplateNodeBeforeTask, Kind: taskDependencyFinishToFinish,
	}
	cycleStart := TaskTemplateNodeDependency{
		TaskItemID: "signed", NodeID: "audit", Direction: taskTemplateTaskBeforeNode, Kind: taskDependencyFinishToStart,
	}
	cycleEnd := TaskTemplateNodeDependency{
		TaskItemID: "audit", NodeID: "ship", Direction: taskTemplateNodeBeforeTask, Kind: taskDependencyFinishToFinish,
	}
	sameLocalID := TaskTemplateNodeDependency{
		TaskItemID: "audit", NodeID: "audit", Direction: taskTemplateNodeBeforeTask, Kind: taskDependencyFinishToStart,
	}
	unknownNode := taskBeforeStart
	unknownNode.NodeID = "missing"
	duplicateKind := taskBeforeStart
	duplicateKind.Kind = taskDependencyFinishToFinish
	for _, test := range []struct {
		name         string
		workflowID   string
		dependencies []TaskTemplateNodeDependency
		code         string
		itemID       string
	}{
		{name: "both directions, including first node gate", workflowID: "delivery", dependencies: []TaskTemplateNodeDependency{taskBeforeStart, nodeBeforeSigned}},
		{name: "same ID in different namespaces", workflowID: "delivery", dependencies: []TaskTemplateNodeDependency{sameLocalID}},
		{name: "workflow scope only", workflowID: "delivery"},
		{name: "unbound workflow", workflowID: "unbound", code: "invalid_task_template_parent_workflow"},
		{name: "bound status workflow", workflowID: "status-only", code: "invalid_task_template_parent_workflow"},
		{name: "missing node", workflowID: "delivery", dependencies: []TaskTemplateNodeDependency{unknownNode}, code: "invalid_task_template_node_dependency", itemID: "audit"},
		{name: "same ordered endpoint pair", workflowID: "delivery", dependencies: []TaskTemplateNodeDependency{taskBeforeStart, duplicateKind}, code: "invalid_task_template_node_dependency", itemID: "audit"},
		{name: "combined native, authored, and task cycle", workflowID: "delivery", dependencies: []TaskTemplateNodeDependency{cycleStart, cycleEnd}, code: "task_template_node_dependency_cycle", itemID: "audit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			template := base
			template.ParentWorkflowID, template.NodeDependencies = test.workflowID, test.dependencies
			templates := []TaskTemplate{template}
			assertTaskTemplateNodeIssue(t, validateTaskTemplateCreateForms(definition, templates), test.code)

			var issues []TemplatePublicationLocation
			collectTemplateTaskIssues(templates, map[string]Type{
				"parent": {ID: "parent", Workflow: defaultWorkflow()},
				"task":   {ID: "task", IsTask: true, Workflow: defaultWorkflow()},
			}, nil, &definition, func(err error, location TemplatePublicationLocation) {
				assertTaskTemplateNodeIssue(t, err, test.code)
				issues = append(issues, location)
			})
			if test.code == "" && len(issues) != 0 {
				t.Fatalf("valid template got preflight issues: %+v", issues)
			}
			if test.code != "" && (len(issues) != 1 || issues[0].ID != base.ID || issues[0].ItemID != test.itemID) {
				t.Fatalf("expected preflight issue on task item %q, got %+v", test.itemID, issues)
			}
		})
	}
}

func TestTaskTemplateNodeDependencyScheduleRules(t *testing.T) {
	unlinked := false
	parent := ProjectWorkItemType{WorkflowIDs: []string{"delivery"}}
	flow := ProjectNodeFlow{
		Nodes:         []ProjectWorkflowNode{{ID: "start"}, {ID: "review"}, {ID: "parallel"}},
		Edges:         []ProjectNodeEdge{{From: "start", To: "review"}, {From: "start", To: "parallel"}},
		ScheduleRules: []ProjectNodeScheduleRule{{SourceNodeID: "parallel", TargetNodeID: "review", SourceDate: "finish", TargetDate: "start"}},
	}
	workflows := map[string]ProjectWorkflow{"delivery": {ID: "delivery", NodeFlow: &flow}}
	reviewBeforeTask := TaskTemplateNodeDependency{
		TaskItemID: "review-task", NodeID: "review", Direction: taskTemplateNodeBeforeTask, Kind: taskDependencyFinishToStart,
	}
	taskBeforeParallel := TaskTemplateNodeDependency{
		TaskItemID: "review-task", NodeID: "parallel", Direction: taskTemplateTaskBeforeNode, Kind: taskDependencyFinishToFinish,
	}
	template := TaskTemplate{ParentWorkflowID: "delivery", Items: []TaskTemplateItem{{ID: "review-task"}}}
	check := func(code string) {
		t.Helper()
		_, err := validateTaskTemplateNodeDependencies(template, parent, workflows)
		assertTaskTemplateNodeIssue(t, err, code)
	}

	flow.ActivityDependencies = []ProjectNodeActivityDependency{
		{TargetNodeID: "parallel", PredecessorNodeID: "review", Kind: taskDependencyFinishToFinish},
	}
	template.NodeDependencies = []TaskTemplateNodeDependency{reviewBeforeTask}
	check("task_template_schedule_rule_cycle")
	flow.ActivityDependencies[0].ScheduleLinked = &unlinked
	check("")

	flow.ActivityDependencies = nil
	template.NodeDependencies = []TaskTemplateNodeDependency{reviewBeforeTask, taskBeforeParallel}
	check("task_template_schedule_rule_cycle")
	template.NodeDependencies[1].ScheduleLinked = &unlinked
	check("")
	flow.ActivityDependencies = []ProjectNodeActivityDependency{
		{TargetNodeID: "review", PredecessorNodeID: "parallel", Kind: taskDependencyFinishToFinish, ScheduleLinked: &unlinked},
	}
	check("task_template_node_dependency_cycle")

	flow.ActivityDependencies = nil
	template.Items = append(template.Items, TaskTemplateItem{ID: "finish-task", DependsOn: []string{"review-task"}})
	taskBeforeParallel.TaskItemID = "finish-task"
	template.NodeDependencies = []TaskTemplateNodeDependency{reviewBeforeTask, taskBeforeParallel}
	check("task_template_schedule_rule_cycle")
	template.Items[1].ScheduleExcludedPredecessorIDs = []string{"review-task"}
	check("")
	flow.ActivityDependencies = []ProjectNodeActivityDependency{
		{TargetNodeID: "review", PredecessorNodeID: "parallel", Kind: taskDependencyFinishToFinish, ScheduleLinked: &unlinked},
	}
	check("task_template_node_dependency_cycle")
}

func TestTaskTemplateNodeDependencyDraftShape(t *testing.T) {
	valid := TaskTemplateNodeDependency{TaskItemID: "item", NodeID: "node", Direction: taskTemplateNodeBeforeTask, Kind: taskDependencyFinishToStart}
	assertTaskTemplateNodeIssue(t, validateTaskTemplateNodeDependencyShape(TaskTemplate{
		NodeDependencies: []TaskTemplateNodeDependency{valid},
	}), "invalid_task_template_parent_workflow")
	for _, dependencies := range [][]TaskTemplateNodeDependency{
		{{TaskItemID: "bad:id", NodeID: valid.NodeID, Direction: valid.Direction, Kind: valid.Kind}},
		{{TaskItemID: valid.TaskItemID, NodeID: valid.NodeID, Direction: "reverse", Kind: valid.Kind}},
		{{TaskItemID: valid.TaskItemID, NodeID: valid.NodeID, Direction: valid.Direction, Kind: "start_to_finish"}},
		make([]TaskTemplateNodeDependency, configmodel.MaxTaskTemplateNodeDependencies+1),
	} {
		assertTaskTemplateNodeIssue(t, validateTaskTemplateNodeDependencyShape(TaskTemplate{
			ParentWorkflowID: "delivery", NodeDependencies: dependencies,
		}), "invalid_task_template_node_dependency")
	}
	linked, unlinked := true, false
	defaultLink, disabledLink := valid, valid
	defaultLink.ScheduleLinked, disabledLink.NodeID, disabledLink.ScheduleLinked = &linked, "another-node", &unlinked
	dependencies := []TaskTemplateNodeDependency{defaultLink, disabledLink}
	templates := []TaskTemplate{{ID: "pack", Name: "事项工序", ParentTypeID: "parent", ParentWorkflowID: "delivery",
		Items: []TaskTemplateItem{{ID: "item", Title: "任务", TypeID: "task"}}, NodeDependencies: dependencies}}
	types := map[string]Type{"parent": {ID: "parent"}, "task": {ID: "task", IsTask: true, Workflow: defaultWorkflow()}}
	assertTaskTemplateNodeIssue(t, normalizeTaskTemplates(templates, types, nil), "")
	if templates[0].NodeDependencies[0].ScheduleLinked != nil || dependencies[0].ScheduleLinked != &linked {
		t.Fatal("explicit true should normalize to the omitted default on a copy")
	}
	if got := templates[0].NodeDependencies[1].ScheduleLinked; got == nil || *got || got == &unlinked {
		t.Fatal("explicit false should survive on a copy")
	}
}

func TestTaskTemplateDateRulesPublication(t *testing.T) {
	parent := ProjectWorkItemType{ID: "parent", WorkflowIDs: []string{"delivery"}}
	flow := &ProjectNodeFlow{
		Nodes: []ProjectWorkflowNode{{ID: "start"}, {ID: "audit"}, {ID: "ship"}},
		Edges: []ProjectNodeEdge{{From: "start", To: "audit"}, {From: "start", To: "ship"}},
		ScheduleRules: []ProjectNodeScheduleRule{{
			SourceNodeID: "ship", TargetNodeID: "audit", SourceDate: "finish", TargetDate: "start",
		}},
	}
	definition := ProjectDefinition{
		Types:     []ProjectWorkItemType{parent, {ID: "task", IsTask: true}},
		Workflows: []ProjectWorkflow{{ID: "delivery", NodeFlow: flow}},
	}
	template := TaskTemplate{ID: "pack", Name: "交付工序", ParentTypeID: parent.ID, ParentWorkflowID: "delivery",
		Items: []TaskTemplateItem{{ID: "package", Title: "打包", TypeID: "task"}},
		NodeDependencies: []TaskTemplateNodeDependency{
			{TaskItemID: "package", NodeID: "audit", Direction: taskTemplateNodeBeforeTask, Kind: taskDependencyFinishToStart},
			{TaskItemID: "package", NodeID: "ship", Direction: taskTemplateTaskBeforeNode, Kind: taskDependencyFinishToStart},
		},
	}
	templates := []TaskTemplate{template}
	assertTaskTemplateNodeIssue(t, validateTaskTemplateCreateForms(definition, templates), "task_template_schedule_rule_cycle")
	var locations []TemplatePublicationLocation
	collectTemplateTaskIssues(templates, map[string]Type{
		"parent": {ID: "parent", Workflow: defaultWorkflow()},
		"task":   {ID: "task", IsTask: true, Workflow: defaultWorkflow()},
	}, nil, &definition, func(err error, location TemplatePublicationLocation) {
		assertTaskTemplateNodeIssue(t, err, "task_template_schedule_rule_cycle")
		locations = append(locations, location)
	})
	if len(locations) != 1 || locations[0].ID != template.ID {
		t.Fatalf("expected mixed date rule cycle on task template %q, got %+v", template.ID, locations)
	}
	flow.ScheduleRules[0].SourceNodeID, flow.ScheduleRules[0].TargetNodeID = "audit", "ship"
	assertTaskTemplateNodeIssue(t, validateTaskTemplateCreateForms(definition, templates), "")
}

func TestTaskTemplateCreationRuleWorkflowScope(t *testing.T) {
	types := map[string]Type{
		"parent": {ID: "parent", Fields: []Field{{ID: "class", Kind: "select", Options: []Option{{ID: "main"}}}}},
		"task":   {ID: "task", IsTask: true, Workflow: defaultWorkflow()},
	}
	fallback := func(id, scope string) TaskTemplate {
		return TaskTemplate{ID: id, Name: id, ParentTypeID: "parent", ParentWorkflowID: scope, DefaultOnCreate: true,
			Items: []TaskTemplateItem{{ID: "item", Title: "任务", TypeID: "task"}}}
	}
	condition := func(id, scope string) TaskTemplate {
		template := fallback(id, scope)
		template.DefaultOnCreate = false
		template.CreateCondition = &TaskTemplateCreateCondition{FieldID: "class", OptionID: "main", Priority: 1}
		return template
	}
	generic, scoped := fallback("generic", ""), fallback("delivery", "delivery")
	first, second := condition("generic-condition", ""), condition("scoped-condition", "delivery")
	assertTaskTemplateNodeIssue(t, normalizeTaskTemplates([]TaskTemplate{generic, scoped, first, second}, types, nil), "")
	assertTaskTemplateNodeIssue(t, normalizeTaskTemplates([]TaskTemplate{scoped, fallback("same-scope", "delivery")}, types, nil), "duplicate_default_task_template")
	assertTaskTemplateNodeIssue(t, normalizeTaskTemplates([]TaskTemplate{second, condition("same-condition", "delivery")}, types, nil), "duplicate_task_template_create_condition")
}

func TestTaskTemplateImportRewritesParentWorkflowScope(t *testing.T) {
	unlinked := false
	rule := TaskTemplateNodeDependency{TaskItemID: "item", NodeID: "node", Direction: taskTemplateTaskBeforeNode, Kind: taskDependencyFinishToFinish, ScheduleLinked: &unlinked}
	template := TaskTemplate{ID: "pack", ParentTypeID: "parent", ParentWorkflowID: "delivery", NodeDependencies: []TaskTemplateNodeDependency{rule}}
	component := projectImportComponent{Ref: ProjectTemplateImportReference{Kind: projectTemplateComponentTask, ID: template.ID}, Definition: template}
	workflow := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "delivery"}
	source := rewriteProjectImportComponent(component, nil, "", "工序")
	if !slices.Contains(source.Dependencies, workflow) {
		t.Fatalf("parent workflow is missing from component dependencies: %+v", source.Dependencies)
	}
	result := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{workflow: "alternate-delivery"}, "", "工序")
	imported := result.Definition.(TaskTemplate)
	if imported.ParentWorkflowID != "alternate-delivery" || !reflect.DeepEqual(imported.NodeDependencies, []TaskTemplateNodeDependency{rule}) {
		t.Fatalf("parent workflow or workflow-local IDs were not rewritten correctly: %+v", imported)
	}
	imported.NodeDependencies[0].NodeID = "changed"
	*imported.NodeDependencies[0].ScheduleLinked = true
	if template.NodeDependencies[0].NodeID != rule.NodeID || *template.NodeDependencies[0].ScheduleLinked {
		t.Fatal("editing the import mutated the original template")
	}
}

func assertTaskTemplateNodeIssue(t *testing.T, err error, code string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	var issue *Error
	if !errors.As(err, &issue) || issue.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}
