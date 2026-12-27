package configengine

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestProjectFormConditionPublication(t *testing.T) {
	condition := func(id, value string) *ProjectFormCondition {
		return &ProjectFormCondition{FieldID: id, Equals: json.RawMessage(value)}
	}
	for _, tt := range []struct {
		name   string
		change func(*ProjectDefinition)
	}{
		{"unbound controller", func(d *ProjectDefinition) {
			d.Forms[0].Fields[0].VisibleWhen.FieldID = "unbound"
		}},
		{"role restriction", func(d *ProjectDefinition) {
			d.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
		}},
		{"group restriction", func(d *ProjectDefinition) {
			d.Types[0].FieldBindings[1].ReadGroupIDs = []string{"private"}
		}},
		{"text controller", func(d *ProjectDefinition) {
			d.Forms[0].Fields[0].ReadOnlyWhen.FieldID = "notes"
		}},
		{"unknown option", func(d *ProjectDefinition) {
			d.Forms[0].Fields[0].ReadOnlyWhen.Equals = json.RawMessage(`"missing"`)
		}},
		{"wrong scalar", func(d *ProjectDefinition) {
			d.Forms[0].Fields[0].VisibleWhen.Equals = json.RawMessage(`"false"`)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := projectFormTestConfiguration()
			d.Forms[1].Fields = nil
			d.Forms[0].Fields = []ProjectFormField{{
				FieldID:      "evidence",
				VisibleWhen:  condition("approved", "false"),
				ReadOnlyWhen: condition("priority", `"urgent"`),
			}}
			tt.change(&d)
			if err := NormalizeProjectDefinition(&d); err != nil {
				t.Fatal(err)
			}
			if err := ValidateProjectPublication(d); !errs.HasCode(err, "invalid_project_form_condition") {
				t.Fatalf("publication error = %v", err)
			}
		})
	}
}

func TestProjectFormConditionChain(t *testing.T) {
	id := func(i int) string { return "switch_" + strconv.Itoa(i) }
	condition := func(i int) *ProjectFormCondition {
		return &ProjectFormCondition{FieldID: id(i), Equals: json.RawMessage("true")}
	}
	d := projectFormTestConfiguration()
	d.Fields, d.Types[0].FieldBindings, d.Forms[0].Fields = nil, nil, nil
	d.Forms[1].Fields = []ProjectFormField{{FieldID: id(79), ReadOnlyWhen: condition(0)}}
	d.Forms[4].Fields = nil
	for i := range 80 {
		d.Fields = append(d.Fields, ProjectField{ID: id(i), Key: id(i), Name: id(i), Kind: "boolean"})
		d.Types[0].FieldBindings = append(d.Types[0].FieldBindings, ProjectFieldBinding{FieldID: id(i)})
		field := ProjectFormField{FieldID: id(i)}
		if i < 79 {
			field.VisibleWhen = condition(i + 1)
			if i > 1 {
				field.RequiredWhen = condition(79)
			}
		}
		d.Forms[0].Fields = append(d.Forms[0].Fields, field)
	}
	if err := NormalizeProjectDefinition(&d); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProjectPublication(d); err != nil {
		t.Fatalf("acyclic forms with shared controllers: %v", err)
	}
	d.Forms[0].Fields[79].RequiredWhen = condition(0)
	if err := ValidateProjectPublication(d); err != nil {
		t.Fatalf("a requirement counted as part of a cycle: %v", err)
	}
	d.Forms[0].Fields[79].ReadOnlyWhen = condition(0)
	var issues []TemplatePublicationLocation
	if err := CollectProjectTemplatePublicationIssues(d, nil, func(err error, loc TemplatePublicationLocation) {
		if !errs.HasCode(err, "invalid_project_form_condition") {
			t.Fatalf("unexpected error: %v", err)
		}
		issues = append(issues, loc)
	}); err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Section != "forms" || issues[0].ID != "create" || issues[0].ItemID != id(0) {
		t.Fatalf("cycle location = %+v", issues)
	}
}

func TestFormulaFieldFormConditions(t *testing.T) {
	d := projectFormTestConfiguration()
	d.Fields = append(d.Fields, ProjectField{
		ID: "summary", Key: "summary", Name: "汇总", Kind: formulaFieldKind,
		Formula: &FormulaDefinition{ResultKind: "text", Expression: FormulaExpression{Op: "literal", Kind: "text", Value: json.RawMessage(`"x"`)}},
	})
	d.Types[0].FieldBindings = append(d.Types[0].FieldBindings, ProjectFieldBinding{FieldID: "summary"})
	condition := &ProjectFormCondition{FieldID: "approved", Equals: json.RawMessage("true")}
	d.Forms[1].Fields = append(d.Forms[1].Fields, ProjectFormField{FieldID: "summary", VisibleWhen: condition})
	if err := NormalizeProjectDefinition(&d); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProjectPublication(d); err != nil {
		t.Fatalf("formula detail visibility was rejected: %v", err)
	}
	d.Forms[1].Fields[len(d.Forms[1].Fields)-1].ReadOnlyWhen = condition
	if err := ValidateProjectPublication(d); !errs.HasCode(err, "invalid_formula_form") {
		t.Fatalf("formula readOnlyWhen error = %v, want invalid_formula_form", err)
	}
}

func TestDisabledAndParentOptionPublicationRefusals(t *testing.T) {
	baseDefinition := func() ProjectDefinition {
		return ProjectDefinition{
			Revision: 1,
			Fields: []ProjectField{{
				ID: "cat", Key: "cat", Name: "分类", Kind: "select",
				Options: []Option{
					{ID: "root", Label: "根"},
					{ID: "leaf_ok", Label: "可用叶子", ParentID: "root"},
					{ID: "leaf_off", Label: "停用叶子", ParentID: "root", Disabled: true},
					{ID: "off_branch", Label: "停用分支", Disabled: true},
					{ID: "off_child", Label: "停用分支子项", ParentID: "off_branch"},
				},
			}},
			Roles: []ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
			Workflows: []ProjectWorkflow{
				{
					ID: "wf-main", Key: "wf-main", Name: "主流程", InitialStatusID: "todo",
					Statuses: []WorkflowStatus{
						{ID: "todo", Name: "待开始", Category: "todo"},
						{ID: "doing", Name: "进行中", Category: "in_progress"},
						{ID: "done", Name: "已完成", Category: "done"},
					},
					Transitions: []ProjectWorkflowTransition{{From: "todo", To: "doing"}, {From: "doing", To: "done"}},
				},
				{
					ID: "wf-node", Key: "wf-node", Name: "节点流", InitialStatusID: "todo",
					Statuses: []WorkflowStatus{
						{ID: "todo", Name: "待开始", Category: "todo"},
						{ID: "doing", Name: "进行中", Category: "in_progress"},
						{ID: "done", Name: "已完成", Category: "done"},
					},
					NodeFlow: &ProjectNodeFlow{
						StartNodeID: "n1", InProgressStatusID: "doing", CompletedStatusID: "done",
						Nodes: []ProjectWorkflowNode{
							{ID: "n1", Name: "开始", Completion: "any", RoleIDs: []string{"lead"}},
							{ID: "n2", Name: "复核", Completion: "any", RoleIDs: []string{"lead"}},
							{ID: "n3", Name: "结束", Completion: "any", RoleIDs: []string{"lead"}},
						},
						Edges: []ProjectNodeEdge{
							// Edge conditions with disabled options stay valid.
							{From: "n1", To: "n2", Condition: &ProjectNodeCondition{FieldID: "cat", Equals: json.RawMessage(`"leaf_off"`)}},
							{From: "n1", To: "n3", Otherwise: true},
						},
					},
				},
			},
			Types: []ProjectWorkItemType{
				{
					ID: "story", Key: "story", Name: "需求",
					RoleIDs: []string{"lead"}, WorkflowIDs: []string{"wf-main", "wf-node"}, DefaultWorkflowID: "wf-main",
					FieldBindings: []ProjectFieldBinding{{FieldID: "cat", DefaultValue: json.RawMessage(`"leaf_ok"`)}},
					// Visibility conditions with disabled options stay valid.
					VisibilityRules: []WorkItemVisibilityRule{{
						ID: "vis-1", Name: "可见规则", Match: "all",
						Conditions:   []WorkItemVisibilityCondition{{FieldID: "cat", Operator: "equals", Value: json.RawMessage(`"leaf_off"`)}},
						Participants: true,
					}},
				},
				{
					ID: "task", Key: "task", Name: "任务", IsTask: true,
					WorkflowIDs: []string{"wf-main"}, DefaultWorkflowID: "wf-main",
					FieldBindings: []ProjectFieldBinding{{FieldID: "cat"}},
				},
			},
			Forms:     []ProjectForm{},
			Relations: []Relation{},
		}
	}

	type issueEntry struct {
		err error
		loc TemplatePublicationLocation
	}
	collectDefIssues := func(def ProjectDefinition) []issueEntry {
		t.Helper()
		if err := NormalizeProjectDefinition(&def); err != nil {
			t.Fatalf("normalize definition: %v", err)
		}
		var out []issueEntry
		if err := CollectProjectTemplatePublicationIssues(def, nil, func(err error, loc TemplatePublicationLocation) {
			out = append(out, issueEntry{err: err, loc: loc})
		}); err != nil {
			t.Fatalf("collect publication issues: %v", err)
		}
		return out
	}

	// Baseline with disabled option only in conditions (visibility + node edge) publishes cleanly.
	if issues := collectDefIssues(baseDefinition()); len(issues) != 0 {
		t.Fatalf("baseline with disabled option in conditions only should publish, got %+v", issues)
	}

	// 1. Default value with disabled option, ancestor-disabled option, and parent option.
	for _, tc := range []struct {
		name  string
		value string
		code  string
	}{
		{"disabled default", `"leaf_off"`, "field_option_disabled"},
		{"ancestor disabled default", `"off_child"`, "field_option_disabled"},
		{"parent default", `"root"`, "field_option_has_children"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := baseDefinition()
			def.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(tc.value)
			issues := collectDefIssues(def)
			if len(issues) != 1 || !errs.HasCode(issues[0].err, tc.code) ||
				issues[0].loc.Section != "types" || issues[0].loc.ID != "story" || issues[0].loc.ItemID != "cat" {
				t.Fatalf("got issues %+v, want %s at types/story/cat", issues, tc.code)
			}
		})
	}

	// 2. Workflow selection rule with disabled option.
	t.Run("workflow selection rule disabled option", func(t *testing.T) {
		def := baseDefinition()
		def.Types[0].WorkflowSelectionRules = []WorkflowSelectionRule{{
			ID: "sel-1", WorkflowID: "wf-node",
			Conditions: []ProjectFormCondition{{FieldID: "cat", Equals: json.RawMessage(`"leaf_off"`)}},
		}}
		issues := collectDefIssues(def)
		if len(issues) != 1 || !errs.HasCode(issues[0].err, "field_option_disabled") ||
			issues[0].loc.Section != "types" || issues[0].loc.ID != "story" || issues[0].loc.ItemID != "sel-1" {
			t.Fatalf("got issues %+v, want field_option_disabled at types/story/sel-1", issues)
		}
	})

	// 3. Task resource with disabled option.
	t.Run("task resource disabled option", func(t *testing.T) {
		def := baseDefinition()
		def.TaskResources = []ProjectTaskResource{{
			ID: "res-1", Key: "res-1", Name: "标准任务", TypeID: "task",
			Values: map[string]json.RawMessage{"cat": json.RawMessage(`"off_child"`)},
		}}
		issues := collectDefIssues(def)
		if len(issues) != 1 || !errs.HasCode(issues[0].err, "field_option_disabled") ||
			issues[0].loc.Section != "taskResources" || issues[0].loc.ID != "res-1" {
			t.Fatalf("got issues %+v, want field_option_disabled at taskResources/res-1", issues)
		}
	})

	// 4. Node deliverable generation with disabled option.
	t.Run("node deliverable disabled option", func(t *testing.T) {
		def := baseDefinition()
		def.Types = append(def.Types, ProjectWorkItemType{
			ID: "document", Key: "document", Name: "文档", WorkflowIDs: []string{"wf-main"}, DefaultWorkflowID: "wf-main",
			FieldBindings: []ProjectFieldBinding{{FieldID: "cat"}},
		})
		def.Workflows[1].NodeFlow.Nodes[0].PlanDeliverables = &ProjectPlanDeliverables{
			Generate: []ProjectPlanDeliverableGeneration{{
				ID: "gen-1", TargetTypeID: "document", Title: "交付文档",
				Values: map[string]json.RawMessage{"cat": json.RawMessage(`"leaf_off"`)},
			}},
		}
		issues := collectDefIssues(def)
		if len(issues) != 1 || !errs.HasCode(issues[0].err, "field_option_disabled") ||
			issues[0].loc.Section != "workflows" || issues[0].loc.ID != "wf-node" || issues[0].loc.ItemID != "gen-1" {
			t.Fatalf("got issues %+v, want field_option_disabled at workflows/wf-node/gen-1", issues)
		}
	})

	// 5. Relation restriction refuses parent option while keeping disabled options non-blocking.
	t.Run("relation targetOptionId parent refused and disabled allowed", func(t *testing.T) {
		def := baseDefinition()
		def.Relations = []Relation{{
			ID: "rel-parent", Name: "指向父项", ReverseName: "反向",
			SourceTypeID: "story", TargetTypeID: "task", TargetFieldID: "cat", TargetOptionID: "root",
		}}
		issues := collectDefIssues(def)
		if len(issues) != 1 || !errs.HasCode(issues[0].err, "field_option_has_children") ||
			issues[0].loc.Section != "relations" || issues[0].loc.ID != "rel-parent" {
			t.Fatalf("got issues %+v, want field_option_has_children at relations/rel-parent", issues)
		}
		def.Relations[0].TargetOptionID = "leaf_off"
		if issues := collectDefIssues(def); len(issues) != 0 {
			t.Fatalf("relation referencing disabled leaf should stay publishable, got %+v", issues)
		}
	})

	// 6. Task template & automation template section issues.
	t.Run("task template and automation template", func(t *testing.T) {
		def := baseDefinition()
		if err := NormalizeProjectDefinition(&def); err != nil {
			t.Fatal(err)
		}
		cfg := MaterializeProjectDefinition(def)
		cfg.TaskTemplates = []TaskTemplate{{
			ID: "tpl-1", Name: "任务模板", ParentTypeID: "story",
			Items: []TaskTemplateItem{{
				ID: "item-1", Title: "步骤一", TypeID: "task",
				Values: map[string]json.RawMessage{"cat": json.RawMessage(`"leaf_off"`)},
			}},
		}}
		cfg.AutomationTemplates = []AutomationTemplate{
			{
				// Disabled option in condition stays valid when action writes an enabled leaf.
				ID: "auto-cond-ok", Name: "条件允许停用选项",
				Trigger:    AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
				Conditions: []AutomationCondition{{FieldID: "cat", Operator: "eq", Value: json.RawMessage(`"leaf_off"`)}},
				Actions:    []AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"cat": json.RawMessage(`"leaf_ok"`)}}},
			},
			{
				// Disabled option in action is refused at automationTemplates/auto-bad.
				ID: "auto-bad", Name: "动作写入停用选项",
				Trigger: AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
				Actions: []AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"cat": json.RawMessage(`"leaf_off"`)}}},
			},
		}
		var issues []issueEntry
		if err := CollectProjectTemplateSectionIssues(TemplateBundle{Config: cfg, Definition: def}, nil, func(err error, loc TemplatePublicationLocation) {
			issues = append(issues, issueEntry{err: err, loc: loc})
		}); err != nil {
			t.Fatal(err)
		}
		if len(issues) != 2 {
			t.Fatalf("expected 2 issues (taskTemplate + automationTemplate), got %+v", issues)
		}
		if !errs.HasCode(issues[0].err, "field_option_disabled") || issues[0].loc.Section != "taskTemplates" ||
			issues[0].loc.ID != "tpl-1" || issues[0].loc.ItemID != "item-1" {
			t.Fatalf("unexpected task template issue: %+v", issues[0])
		}
		if !errs.HasCode(issues[1].err, "field_option_disabled") || issues[1].loc.Section != "automationTemplates" ||
			issues[1].loc.ID != "auto-bad" {
			t.Fatalf("unexpected automation template issue: %+v", issues[1])
		}
	})
}
