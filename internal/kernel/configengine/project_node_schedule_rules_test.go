package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestProjectNodeScheduleRuleDraftShape(t *testing.T) {
	valid := ProjectNodeScheduleRule{SourceNodeID: "a", TargetNodeID: "b", SourceDate: "start", TargetDate: "finish", OffsetWorkdays: -366}
	other := ProjectNodeScheduleRule{SourceNodeID: "a", TargetNodeID: "c", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 366}
	rules := []ProjectNodeScheduleRule{other, valid}
	flow := ProjectNodeFlow{ScheduleRules: rules}
	if err := normalizeProjectNodeFlowDraft(&flow); err != nil || !slices.Equal(flow.ScheduleRules, []ProjectNodeScheduleRule{valid, other}) ||
		!slices.Equal(rules, []ProjectNodeScheduleRule{other, valid}) {
		t.Fatalf("draft normalization should allow unresolved references and sort a copy, got %+v, %v", flow.ScheduleRules, err)
	}

	wrongOffset, wrongDate, wrongID, self, duplicate := valid, valid, valid, valid, valid
	wrongOffset.OffsetWorkdays = 367
	wrongDate.TargetDate = "due"
	wrongID.SourceNodeID = "bad:id"
	self.TargetNodeID = self.SourceNodeID
	duplicate.OffsetWorkdays = 0
	for _, rules := range [][]ProjectNodeScheduleRule{{wrongOffset}, {wrongDate}, {wrongID}, {self}, {valid, duplicate}, make([]ProjectNodeScheduleRule, 251)} {
		var issue *Error
		err := normalizeProjectNodeFlowDraft(&ProjectNodeFlow{ScheduleRules: rules})
		if !errors.As(err, &issue) || issue.Code != "invalid_project_node_schedule_rule" {
			t.Fatalf("invalid draft rules accepted or wrong error returned: %+v, %v", rules, err)
		}
	}
}

func TestProjectNodeScheduleRulesPublication(t *testing.T) {
	dateRule := func(source, target string) ProjectNodeScheduleRule {
		return ProjectNodeScheduleRule{SourceNodeID: source, TargetNodeID: target, SourceDate: "finish", TargetDate: "start"}
	}
	unlinked := false
	for _, tc := range []struct {
		name, code, target string
		rules              []ProjectNodeScheduleRule
		scheduleLinked     *bool
	}{
		{name: "native direction and parallel branches", rules: []ProjectNodeScheduleRule{dateRule("start", "review"), dateRule("review", "parallel")}},
		{name: "missing target", code: "invalid_project_node_schedule_rule", target: "unknown", rules: []ProjectNodeScheduleRule{dateRule("review", "unknown")}},
		{name: "missing source", code: "invalid_project_node_schedule_rule", target: "review", rules: []ProjectNodeScheduleRule{dateRule("unknown", "review")}},
		{name: "native cycle", code: "project_node_schedule_rule_cycle", target: "start", rules: []ProjectNodeScheduleRule{dateRule("review", "start")}},
		{name: "linked runtime dependency cycle", code: "project_node_schedule_rule_cycle", target: "parallel", rules: []ProjectNodeScheduleRule{dateRule("final", "parallel")}},
		{name: "unlinked runtime dependency allows independent dates", rules: []ProjectNodeScheduleRule{dateRule("final", "parallel")}, scheduleLinked: &unlinked},
		{name: "date rules cycle", code: "project_node_schedule_rule_cycle", target: "review", rules: []ProjectNodeScheduleRule{dateRule("review", "parallel"), dateRule("parallel", "review")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := ProjectNodeFlow{StartNodeID: "start", InProgressStatusID: "active", CompletedStatusID: "done",
				Edges: []ProjectNodeEdge{{From: "start", To: "review"}, {From: "start", To: "parallel"}, {From: "review", To: "final"}},
				ActivityDependencies: []ProjectNodeActivityDependency{
					{TargetNodeID: "final", PredecessorNodeID: "parallel", Kind: taskDependencyFinishToFinish, ScheduleLinked: tc.scheduleLinked},
				},
				ScheduleRules: tc.rules,
			}
			for _, id := range []string{"start", "review", "parallel", "final"} {
				flow.Nodes = append(flow.Nodes, ProjectWorkflowNode{ID: id, Name: id, RoleIDs: []string{"owner"}})
			}
			if err := normalizeProjectNodeFlowDraft(&flow); err != nil {
				t.Fatalf("publication-only issue blocked draft: %v", err)
			}
			config := ProjectDefinition{Roles: []ProjectRoleDefinition{{ID: "owner", Name: "负责人"}}, Workflows: []ProjectWorkflow{{
				ID: "delivery", Name: "交付", InitialStatusID: "todo", NodeFlow: &flow,
				Statuses: []WorkflowStatus{
					{ID: "todo", Name: "待开始", Category: "todo"},
					{ID: "active", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
			}}}
			var issue *Error
			var location TemplatePublicationLocation
			visitProjectPublicationIssues(config, func(err error, at TemplatePublicationLocation) bool {
				if !errors.As(err, &issue) {
					t.Fatalf("unexpected publication error: %v", err)
				}
				location = at
				return true
			})
			if tc.code == "" {
				if issue != nil {
					t.Fatalf("valid date rules blocked publication: %v", issue)
				}
				return
			}
			if issue == nil || issue.Code != tc.code || location.Section != "workflows" || location.ID != "delivery" || location.ItemID != tc.target {
				t.Fatalf("expected %s at target %s, got %v at %+v", tc.code, tc.target, issue, location)
			}
		})
	}
}

func TestProjectNodeScheduleRulesSurvivePinnedResourceRedaction(t *testing.T) {
	rule := ProjectNodeScheduleRule{SourceNodeID: "review", TargetNodeID: "gate", SourceDate: "start", TargetDate: "finish", OffsetWorkdays: 2}
	definition := ProjectNodeFlow{
		Nodes: []ProjectWorkflowNode{{ID: "review", ResourceID: "internal-review"}, {ID: "gate"}}, ScheduleRules: []ProjectNodeScheduleRule{rule},
	}
	config := ProjectDefinition{Workflows: []ProjectWorkflow{{ID: "delivery", NodeFlow: &definition}}}
	pinned, err := buildRecordFlow(config, ProjectWorkItemType{WorkflowIDs: []string{"delivery"}}, "delivery", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	definition.ScheduleRules = nil
	var decoded recordFlowSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.NodeFlow.Nodes[0].ResourceID != "" || definition.Nodes[0].ResourceID != "internal-review" ||
		!slices.Equal(decoded.NodeFlow.ScheduleRules, []ProjectNodeScheduleRule{rule}) {
		t.Fatalf("pinning did not retain date rules after resource redaction: %+v", decoded.NodeFlow)
	}
}
