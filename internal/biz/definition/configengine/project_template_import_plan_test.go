package configengine

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

func TestRewriteImportedAutomationAssigneeRole(t *testing.T) {
	source := AutomationAction{Kind: AutomationSetAssignees, Assignees: &automationmodel.AutomationAssignees{
		Kind: "role", RoleID: "qa", Mode: "replace",
	}}
	got := rewriteImportedAutomationAction(source, func(kind, id string) string {
		if kind == projectDefinitionRole && id == "qa" {
			return "local-qa"
		}
		return id
	})
	if got.Assignees.RoleID != "local-qa" || source.Assignees.RoleID != "qa" {
		t.Fatalf("imported role = %q, original = %q", got.Assignees.RoleID, source.Assignees.RoleID)
	}
}

func TestPlanProjectTemplateImportRewritesProjectPartReferences(t *testing.T) {
	source := projectTemplateImportPlanFixture(t)
	targetRelease := &ProjectDefinition{Revision: 7,
		Types:  []ProjectWorkItemType{{ID: "local", Key: "local", Name: "本地事项"}},
		Fields: []ProjectField{{ID: "category", Key: "my_notes", Name: "本地备注", Kind: "text"}},
		Roles:  []ProjectRoleDefinition{{ID: "existing-engineer", Key: "engineer", Name: "工程师", Multiple: true}},
	}
	target := projectTemplateContents{definition: (*targetRelease), config: materializeProjectDefinition(*targetRelease), views: []ProjectTemplateSharedView{{SourceID: "delivery-view", ViewInput: ViewInput{Name: "本地列表", TypeID: "local", Visibility: "shared", Mode: "list"}}}}
	target.config.Modules = append(target.config.Modules, Module{ID: "local-module", Name: "本地入口", TypeID: "local", DefaultViewID: "delivery-view"})
	selections := []ProjectTemplateImportReference{
		{Kind: projectTemplateComponentModule, ID: "deliveries"},
		{Kind: projectTemplateComponentTask, ID: "release-pack"},
		{Kind: projectTemplateComponentAutomation, ID: "auto-task"},
	}
	categoryRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "category"}
	viewRef := ProjectTemplateImportReference{Kind: projectTemplateComponentSharedView, ID: "delivery-view"}
	relationRef := ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "delivers"}
	workflowRef := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "task-flow"}
	beforeSource, _ := source.snapshot()
	beforeTarget, _ := target.snapshot()

	_, items, err := planProjectTemplateImport(source, target, selections, nil)
	if err != nil {
		t.Fatal(err)
	}
	byRef := indexProjectImportPlanItems(items)
	for _, ref := range []ProjectTemplateImportReference{categoryRef, viewRef} {
		if item := byRef[ref]; item.Selected || item.Action != "conflict" || item.ConflictReason != "id_in_use" {
			t.Fatalf("expected an implicit dependency's ID conflict, got %+v", item)
		}
	}
	if !slices.Contains(byRef[selections[0]].Dependencies, viewRef) {
		t.Fatal("the module did not select its default view")
	}
	if !slices.Contains(byRef[selections[1]].Dependencies, categoryRef) {
		t.Fatal("the task template did not select its condition field")
	}

	renames := []ProjectTemplateImportRename{
		{ProjectTemplateImportReference: categoryRef, TargetKey: "delivery_category", TargetName: "交付分类"},
		{ProjectTemplateImportReference: viewRef, TargetName: "新的交付看板"},
		{ProjectTemplateImportReference: relationRef, TargetName: "交付关联"},
		{ProjectTemplateImportReference: workflowRef, TargetKey: "production_flow", TargetName: "交付工序流"},
	}
	merged, items, err := planProjectTemplateImport(source, target, selections, renames)
	if err != nil {
		t.Fatal(err)
	}
	byRef = indexProjectImportPlanItems(items)
	for _, item := range items {
		if item.Action == "conflict" {
			t.Fatalf("unresolved conflict: %+v", item)
		}
	}
	categoryID, viewID := byRef[categoryRef].TargetID, byRef[viewRef].TargetID
	workflowID, relationID := byRef[workflowRef].TargetID, byRef[relationRef].TargetID
	if len(merged.config.Modules) != 2 || merged.config.Modules[0].DefaultViewID != "delivery-view" || merged.config.Modules[1].DefaultViewID != viewID {
		t.Fatalf("default view references: %+v", merged.config.Modules)
	}
	view := merged.views[1]
	if view.SourceID != viewID || view.GroupFieldID != categoryID || view.StatusID != "start" || !reflect.DeepEqual(*view.Columns, []string{"__status", categoryID, "__schedule"}) {
		t.Fatalf("shared view references: %+v", view)
	}
	task := merged.config.TaskTemplates[0].Items[1]
	if task.WorkflowID != workflowID || task.AssigneeRoleID != "existing-engineer" || !reflect.DeepEqual(task.InputFieldIDs, []string{categoryID}) ||
		string(task.Values[categoryID]) != `"normal"` || !reflect.DeepEqual(task.DependsOn, []string{"prepare"}) ||
		task.InitialLinks[0].RelationID != relationID {
		t.Fatalf("task references: %+v", task)
	}
	if condition := merged.config.TaskTemplates[0].CreateCondition; condition == nil ||
		*condition != (TaskTemplateCreateCondition{FieldID: categoryID, OptionID: "normal", Priority: 10}) {
		t.Fatalf("task condition reference: %+v", condition)
	}
	if relation := merged.definition.Relations[0]; relation.TargetFieldID != categoryID || relation.TargetOptionID != "normal" {
		t.Fatalf("relation classification: %+v", relation)
	}
	rule := merged.config.AutomationTemplates[0]
	if rule.Trigger.FieldID != "evidence" || rule.Conditions[0].FieldID != "evidence" ||
		len(rule.Actions) != 1 || rule.Actions[0].TypeID != "deliverable" || string(rule.Actions[0].Values[categoryID]) != `"normal"` || string(rule.Actions[0].Values["task-notes"]) != `"queued"` {
		t.Fatalf("automation references: %+v", rule)
	}

	subset := projectTemplateImportSubset(merged, items)
	if len(subset.definition.Types) != 2 || len(subset.config.Modules) != 1 || len(subset.views) != 1 ||
		len(subset.definition.Roles) != 1 || subset.definition.Roles[0].ID != "existing-engineer" {
		t.Fatalf("invalid subset: %+v", subset)
	}
	if err := validateProjectPublication(subset.definition); err != nil {
		t.Fatal(err)
	}
	if err := subset.validate(); err != nil {
		t.Fatal(err)
	}
	if err := subset.validateAutomationPresets(); err != nil {
		t.Fatal(err)
	}
	subset.config.TaskTemplates[0].Items[1].Values[categoryID][0] = ' '
	if string(merged.config.TaskTemplates[0].Items[1].Values[categoryID]) != `"normal"` {
		t.Fatal("publication subset aliases merged task values")
	}
	subset.config.TaskTemplates[0].CreateCondition.FieldID = "changed"
	if merged.config.TaskTemplates[0].CreateCondition.FieldID != categoryID {
		t.Fatal("publication subset aliases merged task conditions")
	}

	replayed, replayItems, err := planProjectTemplateImport(source, merged, selections, renames)
	if err != nil || !reflect.DeepEqual(merged, replayed) {
		t.Fatalf("repeat import changed merged contents: %v", err)
	}
	for _, item := range replayItems {
		if item.Action != "reuse" || !reflect.DeepEqual(byRef[item.ProjectTemplateImportReference].Dependencies, item.Dependencies) {
			t.Fatalf("repeat import changed the dependency preview: %+v", item)
		}
	}
	afterSource, _ := source.snapshot()
	afterTarget, _ := target.snapshot()
	if string(beforeSource) != string(afterSource) || string(beforeTarget) != string(afterTarget) {
		t.Fatal("planning changed the original source or target")
	}
}

func projectTemplateImportPlanFixture(t *testing.T) projectTemplateContents {
	t.Helper()
	definition := projectImportPlanFixture(t)
	definition.Types[0].FieldBindings[0].WriteRoleIDs = nil
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, ProjectFieldBinding{FieldID: "category"})
	definition.Types[1].IsTask = true
	definition.Types[1].WorkflowIDs, definition.Types[1].DefaultWorkflowID = []string{"task-flow"}, "task-flow"
	definition.Types[1].FieldBindings = []ProjectFieldBinding{{FieldID: "category"}, {FieldID: "task-notes"}}
	definition.Relations[0].TargetFieldID, definition.Relations[0].TargetOptionID = "category", "normal"
	definition.Fields = append(definition.Fields,
		ProjectField{ID: "category", Key: "category", Name: "交付分类", Kind: "select", Options: []Option{{ID: "normal", Label: "常规"}}},
		ProjectField{ID: "task-notes", Key: "task_notes", Name: "工序备注", Kind: "text"})
	definition.Workflows = append(definition.Workflows, ProjectWorkflow{ID: "task-flow", Key: "task_flow", Name: "任务流",
		InitialStatusID: "start", Statuses: []WorkflowStatus{{ID: "start", Name: "待处理", Category: "todo"}}})
	if err := normalizeProjectDefinition(&definition); err != nil {
		t.Fatal(err)
	}
	release := &definition
	contents := projectTemplateContents{definition: (*release), config: materializeProjectDefinition(*release)}
	columns := []string{"__status", "category", "__schedule"}
	contents.views = []ProjectTemplateSharedView{{SourceID: "delivery-view", ViewInput: ViewInput{
		Name: "交付看板", Visibility: "shared", TypeID: "deliverable", Mode: "board", StatusID: "start", GroupFieldID: "category", Columns: &columns,
	}}}
	contents.config.Modules = []Module{{ID: "deliveries", TypeID: "deliverable", Name: "交付入口", DefaultViewID: "delivery-view"}}
	contents.config.TaskTemplates = []TaskTemplate{{ID: "release-pack", Name: "交付工序", ParentTypeID: "request",
		CreateCondition: &TaskTemplateCreateCondition{FieldID: "category", OptionID: "normal", Priority: 10}, Items: []TaskTemplateItem{
			{ID: "prepare", Title: "准备", TypeID: "deliverable"},
			{ID: "ship", Title: "交付", TypeID: "deliverable", WorkflowID: "task-flow", AssigneeRoleID: "engineer", DependsOn: []string{"prepare"},
				InputFieldIDs: []string{"category"}, Values: map[string]json.RawMessage{"category": json.RawMessage(`"normal"`)},
				InitialLinks: []TaskTemplateInitialLink{{RelationID: "delivers", Direction: "reverse"}}},
		}}}
	contents.config.AutomationTemplates = []AutomationTemplate{{ID: "auto-task", Name: "生成交付项", ConditionMatch: "all",
		Trigger:    AutomationTrigger{EventType: "work_item.updated", TypeID: "request", FieldID: "evidence"},
		Conditions: []AutomationCondition{{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"verified"`)}},
		Actions: []AutomationAction{{Kind: "create_record", TypeID: "deliverable", Title: "交付任务",
			Values: map[string]json.RawMessage{"category": json.RawMessage(`"normal"`), "task-notes": json.RawMessage(`"queued"`)}}},
	}}
	return contents
}
