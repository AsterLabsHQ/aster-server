package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestSpaceNodeScheduleRuleDraftShape(t *testing.T) {
	valid := SpaceNodeScheduleRule{SourceNodeID: "a", TargetNodeID: "b", SourceDate: "start", TargetDate: "finish", OffsetWorkdays: -366}
	other := SpaceNodeScheduleRule{SourceNodeID: "a", TargetNodeID: "c", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 366}
	rules := []SpaceNodeScheduleRule{other, valid}
	flow := SpaceNodeFlow{ScheduleRules: rules}
	if err := normalizeSpaceNodeFlowDraft(&flow); err != nil || !slices.Equal(flow.ScheduleRules, []SpaceNodeScheduleRule{valid, other}) ||
		!slices.Equal(rules, []SpaceNodeScheduleRule{other, valid}) {
		t.Fatalf("draft normalization should allow unresolved references and sort a copy, got %+v, %v", flow.ScheduleRules, err)
	}

	wrongOffset, wrongDate, wrongID, self, duplicate := valid, valid, valid, valid, valid
	wrongOffset.OffsetWorkdays = 367
	wrongDate.TargetDate = "due"
	wrongID.SourceNodeID = "bad:id"
	self.TargetNodeID = self.SourceNodeID
	duplicate.OffsetWorkdays = 0
	for _, rules := range [][]SpaceNodeScheduleRule{{wrongOffset}, {wrongDate}, {wrongID}, {self}, {valid, duplicate}, make([]SpaceNodeScheduleRule, 251)} {
		var issue *Error
		err := normalizeSpaceNodeFlowDraft(&SpaceNodeFlow{ScheduleRules: rules})
		if !errors.As(err, &issue) || issue.Code != "invalid_space_node_schedule_rule" {
			t.Fatalf("invalid draft rules accepted or wrong error returned: %+v, %v", rules, err)
		}
	}
}

func TestSpaceNodeScheduleRulesPublication(t *testing.T) {
	dateRule := func(source, target string) SpaceNodeScheduleRule {
		return SpaceNodeScheduleRule{SourceNodeID: source, TargetNodeID: target, SourceDate: "finish", TargetDate: "start"}
	}
	unlinked := false
	for _, tc := range []struct {
		name, code, target string
		rules              []SpaceNodeScheduleRule
		scheduleLinked     *bool
	}{
		{name: "native direction and parallel branches", rules: []SpaceNodeScheduleRule{dateRule("start", "review"), dateRule("review", "parallel")}},
		{name: "missing target", code: "invalid_space_node_schedule_rule", target: "unknown", rules: []SpaceNodeScheduleRule{dateRule("review", "unknown")}},
		{name: "missing source", code: "invalid_space_node_schedule_rule", target: "review", rules: []SpaceNodeScheduleRule{dateRule("unknown", "review")}},
		{name: "native cycle", code: "space_node_schedule_rule_cycle", target: "start", rules: []SpaceNodeScheduleRule{dateRule("review", "start")}},
		{name: "linked runtime dependency cycle", code: "space_node_schedule_rule_cycle", target: "parallel", rules: []SpaceNodeScheduleRule{dateRule("final", "parallel")}},
		{name: "unlinked runtime dependency allows independent dates", rules: []SpaceNodeScheduleRule{dateRule("final", "parallel")}, scheduleLinked: &unlinked},
		{name: "date rules cycle", code: "space_node_schedule_rule_cycle", target: "review", rules: []SpaceNodeScheduleRule{dateRule("review", "parallel"), dateRule("parallel", "review")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := SpaceNodeFlow{StartNodeID: "start", InProgressStatusID: "active", CompletedStatusID: "done",
				Edges: []SpaceNodeEdge{{From: "start", To: "review"}, {From: "start", To: "parallel"}, {From: "review", To: "final"}},
				ActivityDependencies: []SpaceNodeActivityDependency{
					{TargetNodeID: "final", PredecessorNodeID: "parallel", Kind: taskDependencyFinishToFinish, ScheduleLinked: tc.scheduleLinked},
				},
				ScheduleRules: tc.rules,
			}
			for _, id := range []string{"start", "review", "parallel", "final"} {
				flow.Nodes = append(flow.Nodes, SpaceWorkflowNode{ID: id, Name: id, RoleIDs: []string{"owner"}})
			}
			if err := normalizeSpaceNodeFlowDraft(&flow); err != nil {
				t.Fatalf("publication-only issue blocked draft: %v", err)
			}
			config := SpaceConfiguration{Roles: []SpaceRole{{ID: "owner", Name: "负责人"}}, Workflows: []SpaceWorkflow{{
				ID: "delivery", Name: "交付", InitialStatusID: "todo", NodeFlow: &flow,
				Statuses: []WorkflowStatus{
					{ID: "todo", Name: "待开始", Category: "todo"},
					{ID: "active", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
			}}}
			var issue *Error
			var location TemplatePublicationLocation
			visitSpacePublicationIssues(config, func(err error, at TemplatePublicationLocation) bool {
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

func TestSpaceNodeScheduleRulesSurvivePinnedResourceRedaction(t *testing.T) {
	rule := SpaceNodeScheduleRule{SourceNodeID: "review", TargetNodeID: "gate", SourceDate: "start", TargetDate: "finish", OffsetWorkdays: 2}
	definition := SpaceNodeFlow{
		Nodes: []SpaceWorkflowNode{{ID: "review", ResourceID: "internal-review"}, {ID: "gate"}}, ScheduleRules: []SpaceNodeScheduleRule{rule},
	}
	config := SpaceConfiguration{Workflows: []SpaceWorkflow{{ID: "delivery", NodeFlow: &definition}}}
	pinned, err := buildRecordFlow(config, SpaceType{WorkflowIDs: []string{"delivery"}}, "delivery", nil)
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
		!slices.Equal(decoded.NodeFlow.ScheduleRules, []SpaceNodeScheduleRule{rule}) {
		t.Fatalf("pinning did not retain date rules after resource redaction: %+v", decoded.NodeFlow)
	}
}
