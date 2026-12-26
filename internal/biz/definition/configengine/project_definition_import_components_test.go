package configengine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestProjectImportComponentDependenciesAndRewrite(t *testing.T) {
	limit := 5
	unlinked := false
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{{
			ID: "shared", Key: "work", Name: "Work",
			ReadGroupIDs: []string{"shared"},
			TerminationReasons: []TerminationReason{
				{ID: "duplicate", Name: "重复需求"},
				{ID: "obsolete", Name: "已过期", Disabled: true},
			},
			RoleIDs: []string{"shared", "z-role"}, WorkflowIDs: []string{"shared", "node-workflow"}, DefaultWorkflowID: "shared",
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
	if !slices.Equal(mappedType.TerminationReasons, config.Types[0].TerminationReasons) {
		t.Fatalf("termination reasons were not copied during template import: %+v", mappedType.TerminationReasons)
	}
	rewritten.Types[0].TerminationReasons[0].Name = "changed"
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

func TestProjectImportFormConditions(t *testing.T) {
	form := ProjectForm{ID: "detail", Key: "detail", Name: "详情", TypeID: "issue", Context: "detail", Fields: []ProjectFormField{{
		FieldID:      "notes",
		VisibleWhen:  &ProjectFormCondition{FieldID: "approved", Equals: json.RawMessage("false")},
		ReadOnlyWhen: &ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)},
	}}}
	source := ProjectDefinition{Forms: []ProjectForm{form}}
	component := projectImportComponents(source)[0]
	visible := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "approved"}
	locked := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "priority"}
	if !slices.Contains(component.Dependencies, visible) || !slices.Contains(component.Dependencies, locked) {
		t.Fatalf("missing form dependencies: %+v", component.Dependencies)
	}
	remap := map[ProjectTemplateImportReference]string{visible: "new-approved", locked: "new-priority"}
	imported := rewriteProjectImportComponent(component, remap, form.Key, form.Name).Definition.(ProjectForm)
	field := imported.Fields[0]
	if field.VisibleWhen.FieldID != "new-approved" || field.ReadOnlyWhen.FieldID != "new-priority" ||
		string(field.VisibleWhen.Equals) != "false" || string(field.ReadOnlyWhen.Equals) != `"urgent"` {
		t.Fatalf("incorrect conditions: %+v", field)
	}
	field.VisibleWhen.Equals[0], field.ReadOnlyWhen.Equals[1] = 'x', 'x'
	if string(form.Fields[0].VisibleWhen.Equals) != "false" || string(form.Fields[0].ReadOnlyWhen.Equals) != `"urgent"` ||
		!reflect.DeepEqual(component, projectImportComponents(source)[0]) {
		t.Fatal("editing imported conditions changed the template")
	}
	next := component.Definition.(ProjectForm)
	next.Fields[0].VisibleWhen = nil
	changes, affected, _ := DiffProjectDefinitions(source, ProjectDefinition{Forms: []ProjectForm{next}})
	if len(changes) != 1 || changes[0].Kind != "form" || changes[0].Action != "updated" || !affected[form.TypeID] {
		t.Fatalf("condition change lost in publication: %+v, %+v", changes, affected)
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

func TestTerminationReasonsValidationAndCopy(t *testing.T) {
	reasons, err := NormalizeTerminationReasons([]TerminationReason{
		{ID: "dup", Name: " 重复工作项 "},
		{ID: "cancel", Name: "需求取消", Disabled: true},
	})
	if err != nil {
		t.Fatalf("valid termination reasons rejected: %v", err)
	}
	if len(reasons) != 2 || reasons[0].Name != "重复工作项" || !reasons[1].Disabled {
		t.Fatalf("unexpected normalized termination reasons: %+v", reasons)
	}

	// Empty list normalizes to nil.
	if empty, err := NormalizeTerminationReasons(nil); err != nil || empty != nil {
		t.Fatalf("empty reasons = %+v, %v", empty, err)
	}

	// Maximum 30 reasons allowed; 31st is rejected.
	thirty := make([]TerminationReason, MaxTerminationReasons)
	for i := range thirty {
		thirty[i] = TerminationReason{ID: fmt.Sprintf("reason_%02d", i+1), Name: fmt.Sprintf("原因 %d", i+1)}
	}
	if _, err := NormalizeTerminationReasons(thirty); err != nil {
		t.Fatalf("30 termination reasons rejected: %v", err)
	}
	over := append(slices.Clone(thirty), TerminationReason{ID: "reason_31", Name: "原因 31"})
	if _, err := NormalizeTerminationReasons(over); !errs.HasCode(err, "invalid_termination_reasons") {
		t.Fatalf("31 reasons error = %v", err)
	}

	// Invalid ID, duplicate ID, and empty name are rejected.
	for name, bad := range map[string][]TerminationReason{
		"bad_id":     {{ID: "bad id!", Name: "无效"}},
		"dup_id":     {{ID: "dup", Name: "A"}, {ID: "dup", Name: "B"}},
		"empty_name": {{ID: "empty", Name: "   "}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeTerminationReasons(bad); !errs.HasCode(err, "invalid_termination_reasons") {
				t.Fatalf("%s error = %v", name, err)
			}
		})
	}

	// MaterializeProjectDefinition preserves termination reasons on copied definitions.
	def := ProjectDefinition{
		Types: []ProjectWorkItemType{{
			ID:                 "task",
			Key:                "task",
			Name:               "任务",
			WorkflowIDs:        []string{"wf"},
			DefaultWorkflowID:  "wf",
			TerminationReasons: reasons,
		}},
		Workflows: []ProjectWorkflow{{
			ID: "wf", Key: "wf", Name: "默认流程", InitialStatusID: "open",
			Statuses: []WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "done", Name: "已完成", Category: "done"}},
		}},
	}
	if err := NormalizeProjectDefinition(&def); err != nil {
		t.Fatalf("normalize definition: %v", err)
	}
	materialized := MaterializeProjectDefinition(def)
	if !slices.Equal(materialized.Types[0].TerminationReasons, reasons) {
		t.Fatalf("materialized termination reasons = %+v, want %+v", materialized.Types[0].TerminationReasons, reasons)
	}
}

func TestProjectImportPreservesFieldOptionsNumberFormatAndCompletionTips(t *testing.T) {
	decimals := 2
	childDecimals := 0
	source := ProjectDefinition{
		Revision: 1,
		Fields: []ProjectField{
			{
				ID: "cat", Key: "cat", Name: "分类", Kind: "select",
				Options: []Option{
					{ID: "opt_root", Label: "根"},
					{ID: "opt_child", Label: "子项", ParentID: "opt_root"},
					{ID: "opt_old", Label: "已停用", ParentID: "opt_root", Disabled: true},
				},
			},
			{
				ID: "budget", Key: "budget", Name: "预算", Kind: "number",
				NumberFormat: &NumberFormat{Decimals: &decimals, Grouping: true, Style: "plain", Unit: "万元"},
			},
			{
				ID: "items", Key: "items", Name: "明细", Kind: CompoundFieldKind,
				Children: []CompoundFieldChild{
					{
						ID: "sub_cat", Name: "子分类", Kind: "select",
						Options: []Option{
							{ID: "s_root", Label: "类目"},
							{ID: "s_leaf", Label: "明细项", ParentID: "s_root", Disabled: true},
						},
					},
					{
						ID: "qty", Name: "数量", Kind: "number",
						NumberFormat: &NumberFormat{Decimals: &childDecimals, Unit: "件"},
					},
				},
			},
		},
		Roles: []ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []ProjectWorkflow{{
			ID: "wf-node", Key: "wf-node", Name: "交付流", InitialStatusID: "todo",
			Statuses: []WorkflowStatus{
				{ID: "todo", Name: "待开始", Category: "todo"},
				{ID: "doing", Name: "进行中", Category: "in_progress"},
				{ID: "done", Name: "已完成", Category: "done"},
			},
			NodeFlow: &ProjectNodeFlow{
				StartNodeID: "n1", InProgressStatusID: "doing", CompletedStatusID: "done",
				Nodes: []ProjectWorkflowNode{{
					ID: "n1", Name: "复核", Completion: "any", RoleIDs: []string{"lead"},
					CompletionTips: "请确认交付清单与预算无误后再完成",
				}},
			},
		}},
		Types: []ProjectWorkItemType{{
			ID: "story", Key: "story", Name: "需求",
			RoleIDs: []string{"lead"}, WorkflowIDs: []string{"wf-node"}, DefaultWorkflowID: "wf-node",
			FieldBindings: []ProjectFieldBinding{{FieldID: "cat"}, {FieldID: "budget"}, {FieldID: "items"}},
		}},
	}
	if err := NormalizeProjectDefinition(&source); err != nil {
		t.Fatalf("normalize source: %v", err)
	}
	beforeJSON, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	remap := map[ProjectTemplateImportReference]string{
		{Kind: "field", ID: "cat"}:        "new-cat",
		{Kind: "field", ID: "budget"}:     "new-budget",
		{Kind: "field", ID: "items"}:      "new-items",
		{Kind: "role", ID: "lead"}:        "new-lead",
		{Kind: "workflow", ID: "wf-node"}: "new-wf-node",
		{Kind: "type", ID: "story"}:       "new-story",
	}
	var rewritten ProjectDefinition
	for _, component := range projectImportComponents(source) {
		next := rewriteProjectImportComponent(component, remap, "copy-"+component.Key, "Copy "+component.Name)
		appendProjectImportComponent(&rewritten, next)
	}
	if err := NormalizeProjectDefinition(&rewritten); err != nil {
		t.Fatalf("normalize rewritten: %v", err)
	}
	// Verify options (disabled + parentId), numberFormat (field + compound child), and completionTips survive ID rewriting.
	fieldsByID := make(map[string]ProjectField, len(rewritten.Fields))
	for _, f := range rewritten.Fields {
		fieldsByID[f.ID] = f
	}
	if !reflect.DeepEqual(fieldsByID["new-cat"].Options, source.Fields[0].Options) {
		t.Fatalf("select options lost on import rewrite: %+v", fieldsByID["new-cat"].Options)
	}
	if !reflect.DeepEqual(fieldsByID["new-budget"].NumberFormat, source.Fields[1].NumberFormat) {
		t.Fatalf("field numberFormat lost on import rewrite: %+v", fieldsByID["new-budget"].NumberFormat)
	}
	if !reflect.DeepEqual(fieldsByID["new-items"].Children, source.Fields[2].Children) {
		t.Fatalf("compound child options/numberFormat lost on import rewrite: %+v", fieldsByID["new-items"].Children)
	}
	if got := rewritten.Workflows[0].NodeFlow.Nodes[0].CompletionTips; got != "请确认交付清单与预算无误后再完成" {
		t.Fatalf("completionTips lost on import rewrite: %q", got)
	}
	// Mutating rewritten pointers must not mutate source.
	*fieldsByID["new-budget"].NumberFormat.Decimals = 5
	*fieldsByID["new-items"].Children[1].NumberFormat.Decimals = 4
	fieldsByID["new-cat"].Options[2].Disabled = false
	afterJSON, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeJSON) != string(afterJSON) {
		t.Fatal("mutating rewritten import definition leaked into source definition")
	}

	// Verify DiffProjectDefinitions detects changes to disabled, parentId, numberFormat, and completionTips.
	checkDiff := func(name, wantKind, wantID string, mutate func(*ProjectDefinition)) {
		t.Helper()
		var modified ProjectDefinition
		if err := json.Unmarshal(beforeJSON, &modified); err != nil {
			t.Fatal(err)
		}
		mutate(&modified)
		changes, _, _ := DiffProjectDefinitions(source, modified)
		if !slices.ContainsFunc(changes, func(c ProjectDefinitionPublishChange) bool {
			return c.Kind == wantKind && c.ID == wantID && c.Action == "updated"
		}) {
			t.Fatalf("%s change not reported by DiffProjectDefinitions: %+v", name, changes)
		}
	}
	checkDiff("option disabled", "field", "cat", func(d *ProjectDefinition) { d.Fields[0].Options[2].Disabled = false })
	checkDiff("option parentId", "field", "cat", func(d *ProjectDefinition) { d.Fields[0].Options[1].ParentID = "" })
	checkDiff("numberFormat", "field", "budget", func(d *ProjectDefinition) { d.Fields[1].NumberFormat.Unit = "元" })
	checkDiff("completionTips", "workflow", "wf-node", func(d *ProjectDefinition) { d.Workflows[0].NodeFlow.Nodes[0].CompletionTips = "更新提示" })
}
