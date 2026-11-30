package store

import (
	"slices"
	"testing"
)

func TestNormalizeTaskTemplateScheduleRules(t *testing.T) {
	task := func(id string) TaskTemplateScheduleEndpoint { return TaskTemplateScheduleEndpoint{TaskItemID: id} }
	node := func(id string) TaskTemplateScheduleEndpoint { return TaskTemplateScheduleEndpoint{NodeID: id} }
	first := TaskTemplateScheduleRule{Source: node("same"), Target: task("same"), SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2}
	second := TaskTemplateScheduleRule{Source: task("same"), Target: task("later"), SourceDate: "start", TargetDate: "finish", OffsetWorkdays: -2}
	pack := TaskTemplate{ParentWorkflowID: "flow", ScheduleRules: []TaskTemplateScheduleRule{second, first}}
	original := pack.ScheduleRules
	assertTaskTemplateNodeIssue(t, normalizeTaskTemplateScheduleRules(&pack), "")
	if !slices.Equal(pack.ScheduleRules, []TaskTemplateScheduleRule{first, second}) || original[0] != second {
		t.Fatalf("normalization did not independently sort the rules: %+v", pack.ScheduleRules)
	}
	duplicate := first
	duplicate.OffsetWorkdays++
	for _, test := range []struct {
		name, workflow, code string
		rules                []TaskTemplateScheduleRule
	}{
		{name: "task-only needs no workflow", rules: []TaskTemplateScheduleRule{second}},
		{name: "node needs workflow", rules: []TaskTemplateScheduleRule{first}, code: "invalid_task_template_parent_workflow"},
		{name: "duplicate date endpoints", workflow: "flow", rules: []TaskTemplateScheduleRule{first, duplicate}, code: "invalid_task_template_schedule_rule"},
		{name: "bounded rules", rules: make([]TaskTemplateScheduleRule, maxRecordPlanDateRules+1), code: "invalid_task_template_schedule_rule"},
		{name: "one ID per endpoint", workflow: "flow", rules: []TaskTemplateScheduleRule{{Source: TaskTemplateScheduleEndpoint{TaskItemID: "item", NodeID: "node"}, Target: task("later"), SourceDate: "finish", TargetDate: "finish"}}, code: "invalid_task_template_schedule_rule"},
		{name: "no same activity", rules: []TaskTemplateScheduleRule{{Source: task("same"), Target: task("same"), SourceDate: "start", TargetDate: "finish"}}, code: "invalid_task_template_schedule_rule"},
		{name: "offset is bounded", rules: []TaskTemplateScheduleRule{{Source: task("same"), Target: task("later"), SourceDate: "start", TargetDate: "finish", OffsetWorkdays: 367}}, code: "invalid_task_template_schedule_rule"},
		{name: "at least one task", workflow: "flow", rules: []TaskTemplateScheduleRule{{Source: node("start"), Target: node("later"), SourceDate: "finish", TargetDate: "start"}}, code: "invalid_task_template_schedule_rule"},
	} {
		t.Run(test.name, func(t *testing.T) {
			template := TaskTemplate{ParentWorkflowID: test.workflow, ScheduleRules: test.rules}
			assertTaskTemplateNodeIssue(t, normalizeTaskTemplateScheduleRules(&template), test.code)
		})
	}
}

func TestTaskTemplateScheduleRulePublicationGraph(t *testing.T) {
	parent := ProjectWorkItemType{WorkflowIDs: []string{"delivery"}}
	flow := ProjectNodeFlow{
		Nodes:         []ProjectWorkflowNode{{ID: "before"}, {ID: "review"}, {ID: "ship", Milestone: true}},
		Edges:         []ProjectNodeEdge{{From: "before", To: "review"}},
		ScheduleRules: []ProjectNodeScheduleRule{{SourceNodeID: "review", TargetNodeID: "ship", SourceDate: "finish", TargetDate: "finish"}},
	}
	workflows := map[string]ProjectWorkflow{"delivery": {ID: "delivery", NodeFlow: &flow}}
	template := TaskTemplate{ParentWorkflowID: "delivery", Items: []TaskTemplateItem{{ID: "author"}, {ID: "deliver", DependsOn: []string{"author"}}}}
	nodeToTask := TaskTemplateScheduleRule{Source: TaskTemplateScheduleEndpoint{NodeID: "ship"}, Target: TaskTemplateScheduleEndpoint{TaskItemID: "author"}, SourceDate: "finish", TargetDate: "start"}
	taskToNode := TaskTemplateScheduleRule{Source: TaskTemplateScheduleEndpoint{TaskItemID: "deliver"}, Target: TaskTemplateScheduleEndpoint{NodeID: "before"}, SourceDate: "finish", TargetDate: "finish"}
	check := func(code, itemID string) {
		t.Helper()
		item, err := validateTaskTemplateNodeDependencies(template, parent, workflows)
		assertTaskTemplateNodeIssue(t, err, code)
		if item.ID != itemID {
			t.Fatalf("rule issue item = %q, want %q", item.ID, itemID)
		}
	}
	template.ScheduleRules = []TaskTemplateScheduleRule{nodeToTask, taskToNode}
	check("task_template_schedule_rule_cycle", "deliver")
	template.Items[1].ScheduleExcludedPredecessorIDs = []string{"author"}
	check("", "")
	template.ScheduleRules[1].Source.TaskItemID = "missing-task"
	check("invalid_task_template_schedule_rule", "")
	template.ScheduleRules = []TaskTemplateScheduleRule{nodeToTask}
	template.ScheduleRules[0].SourceDate = "start"
	check("invalid_task_template_schedule_rule", "author")
	template.ScheduleRules[0].Source = TaskTemplateScheduleEndpoint{NodeID: "missing-node"}
	check("invalid_task_template_schedule_rule", "author")
}

func TestImportedTaskTemplateScheduleRulesKeepLocalIDs(t *testing.T) {
	original := TaskTemplate{ID: "recipe", ParentWorkflowID: "delivery", ScheduleRules: []TaskTemplateScheduleRule{{
		Source: TaskTemplateScheduleEndpoint{NodeID: "same"}, Target: TaskTemplateScheduleEndpoint{TaskItemID: "same"},
		SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2,
	}}}
	imported := rewriteImportedTemplateTasks(original, "imported", "导入任务模板", func(kind, id string) string {
		if kind == projectDefinitionWorkflow && id == "delivery" {
			return "delivery-copy"
		}
		return id
	})
	if imported.ParentWorkflowID != "delivery-copy" || !slices.Equal(imported.ScheduleRules, original.ScheduleRules) {
		t.Fatalf("import changed local date-rule endpoint IDs: %+v", imported)
	}
	imported.ScheduleRules[0].OffsetWorkdays = 4
	if original.ScheduleRules[0].OffsetWorkdays != 2 {
		t.Fatal("import changed the source template's date rule")
	}
}

func TestTaskTemplateScheduleRulesUseWorkdaysInBothDirections(t *testing.T) {
	calendar := TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []WorkCalendarRule{{Date: "2026-12-10", Working: false}}}
	zero, two := 0, 2
	template := TaskTemplate{
		Items: []TaskTemplateItem{
			{ID: "author", Title: "编写", DurationWorkdays: &two, EstimateMinutes: &zero},
			{ID: "ship", Title: "发布", DependsOn: []string{"author"}},
		},
		ScheduleRules: []TaskTemplateScheduleRule{{Source: TaskTemplateScheduleEndpoint{TaskItemID: "author"},
			Target: TaskTemplateScheduleEndpoint{TaskItemID: "ship"}, SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 1}},
	}
	for _, input := range []TaskTemplateScheduleInput{
		{AnchorDate: "2026-12-07", ScheduleDirection: "forward"},
		{AnchorDate: "2026-12-11", ScheduleDirection: "backward"},
	} {
		t.Run(input.ScheduleDirection, func(t *testing.T) {
			items, err := planTaskTemplateSchedule(t.Context(), calendar, template, input)
			if err != nil || len(items) != 2 {
				t.Fatalf("could not schedule task template: %+v, %v", items, err)
			}
			first, second := items[0].Schedule, items[1].Schedule
			if first.StartDate != "2026-12-07" || first.DueDate != "2026-12-08" || first.EstimateMinutes == nil || *first.EstimateMinutes != 0 ||
				second.StartDate != "2026-12-11" || second.DueDate != "2026-12-11" {
				t.Fatalf("relative rules did not preserve duration and skip the holiday: %+v", items)
			}
		})
	}
	template.ScheduleRules[0].Source = TaskTemplateScheduleEndpoint{NodeID: "release"}
	_, err := planTaskTemplateSchedule(t.Context(), calendar, template, TaskTemplateScheduleInput{AnchorDate: "2026-12-07", ScheduleDirection: "forward"})
	assertTaskTemplateNodeIssue(t, err, "task_template_schedule_parent_rule")
}
