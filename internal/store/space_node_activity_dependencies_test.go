package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestSpaceNodeActivityDependenciesPublication(t *testing.T) {
	fs := SpaceNodeActivityDependency{TargetNodeID: "parallel", PredecessorNodeID: "review", Kind: taskDependencyFinishToStart}
	ff := SpaceNodeActivityDependency{TargetNodeID: "final", PredecessorNodeID: "review", Kind: taskDependencyFinishToFinish}
	for _, scenario := range []struct {
		name         string
		dependencies []SpaceNodeActivityDependency
		code         string
		target       string
	}{
		{name: "independent gates between branches", dependencies: []SpaceNodeActivityDependency{fs, ff}},
		{name: "missing target", dependencies: []SpaceNodeActivityDependency{{TargetNodeID: "absent", PredecessorNodeID: "review", Kind: fs.Kind}},
			code: "invalid_space_node_activity_dependency", target: "absent"},
		{name: "missing predecessor", dependencies: []SpaceNodeActivityDependency{{TargetNodeID: "review", PredecessorNodeID: "absent", Kind: fs.Kind}},
			code: "invalid_space_node_activity_dependency", target: "review"},
		{name: "self dependency", dependencies: []SpaceNodeActivityDependency{{TargetNodeID: "review", PredecessorNodeID: "review", Kind: fs.Kind}},
			code: "invalid_space_node_activity_dependency", target: "review"},
		{name: "duplicate pair of different kinds", dependencies: []SpaceNodeActivityDependency{fs, {TargetNodeID: "parallel", PredecessorNodeID: "review", Kind: ff.Kind}},
			code: "invalid_space_node_activity_dependency", target: "parallel"},
		{name: "cycle against native workflow", dependencies: []SpaceNodeActivityDependency{{TargetNodeID: "start", PredecessorNodeID: "final", Kind: ff.Kind}},
			code: "space_node_activity_dependency_cycle", target: "start"},
		{name: "cycle through an earlier preset and native workflow", dependencies: []SpaceNodeActivityDependency{fs, {TargetNodeID: "review", PredecessorNodeID: "final", Kind: ff.Kind}},
			code: "space_node_activity_dependency_cycle", target: "review"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			flow := SpaceNodeFlow{StartNodeID: "start", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []SpaceWorkflowNode{
					{ID: "start", Name: "开始", RoleIDs: []string{"owner"}},
					{ID: "review", Name: "审核", RoleIDs: []string{"owner"}},
					{ID: "parallel", Name: "并行", RoleIDs: []string{"owner"}},
					{ID: "final", Name: "完成", RoleIDs: []string{"owner"}},
				},
				Edges: []SpaceNodeEdge{
					{From: "start", To: "review"}, {From: "start", To: "parallel"}, {From: "parallel", To: "final"},
				},
				ActivityDependencies: scenario.dependencies,
			}
			config := SpaceConfiguration{Roles: []SpaceRole{{ID: "owner", Name: "负责人"}}, Workflows: []SpaceWorkflow{{
				ID: "delivery", Name: "交付", InitialStatusID: "todo", NodeFlow: &flow,
				Statuses: []WorkflowStatus{
					{ID: "todo", Name: "待开始", Category: "todo"},
					{ID: "active", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
			}}}
			if err := normalizeSpaceNodeFlowDraft(&flow); err != nil {
				t.Fatalf("draft must allow repairing reference and graph issues: %v", err)
			}
			var issue *Error
			var location TemplatePublicationLocation
			visitSpacePublicationIssues(config, func(err error, at TemplatePublicationLocation) bool {
				if !errors.As(err, &issue) {
					t.Fatalf("unexpected issue type: %v", err)
				}
				location = at
				return true
			})
			if scenario.code == "" {
				if issue != nil {
					t.Fatalf("valid preset blocked publication: %v", issue)
				}
				return
			}
			if issue == nil || issue.Code != scenario.code || location.Section != "workflows" || location.ID != "delivery" || location.ItemID != scenario.target {
				t.Fatalf("expected %q on workflow target %q, got %v at %+v", scenario.code, scenario.target, issue, location)
			}
		})
	}
}

func TestSpaceNodeActivityDependencyDraftShape(t *testing.T) {
	linked, unlinked := true, false
	dependencies := []SpaceNodeActivityDependency{
		{TargetNodeID: "target", PredecessorNodeID: "previous", Kind: taskDependencyFinishToStart, ScheduleLinked: &linked},
		{TargetNodeID: "another", PredecessorNodeID: "previous", Kind: taskDependencyFinishToFinish, ScheduleLinked: &unlinked},
	}
	flow := SpaceNodeFlow{ActivityDependencies: dependencies}
	if err := normalizeSpaceNodeFlowDraft(&flow); err != nil {
		t.Fatal(err)
	}
	if flow.ActivityDependencies[0].ScheduleLinked != nil || dependencies[0].ScheduleLinked != &linked {
		t.Fatal("explicit true should normalize to the omitted default on a copy")
	}
	if got := flow.ActivityDependencies[1].ScheduleLinked; got == nil || *got || got == &unlinked {
		t.Fatal("explicit false should survive on a copy")
	}

	for _, dependencies := range [][]SpaceNodeActivityDependency{
		{{TargetNodeID: "target", PredecessorNodeID: "bad:id", Kind: taskDependencyFinishToStart}},
		{{TargetNodeID: "target", PredecessorNodeID: "previous", Kind: "start_to_start"}},
		make([]SpaceNodeActivityDependency, 251),
	} {
		var issue *Error
		err := normalizeSpaceNodeFlowDraft(&SpaceNodeFlow{ActivityDependencies: dependencies})
		if !errors.As(err, &issue) || issue.Code != "invalid_space_node_activity_dependency" {
			t.Fatalf("invalid dependency draft shape accepted or returned wrong error: %v", err)
		}
	}
}

func TestSpaceNodeActivityDependenciesSurvivePinnedResourceRedaction(t *testing.T) {
	dependencies := []SpaceNodeActivityDependency{{TargetNodeID: "gate", PredecessorNodeID: "review", Kind: taskDependencyFinishToStart}}
	definition := SpaceNodeFlow{
		Nodes: []SpaceWorkflowNode{{ID: "review", ResourceID: "internal-review"}, {ID: "gate"}}, ActivityDependencies: dependencies,
	}
	config := SpaceConfiguration{Workflows: []SpaceWorkflow{{ID: "delivery", NodeFlow: &definition}}}
	kind := SpaceType{WorkflowIDs: []string{"delivery"}}
	pinned, err := buildRecordFlow(config, kind, "delivery", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	var decoded recordFlowSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.NodeFlow.Nodes[0].ResourceID != "" || definition.Nodes[0].ResourceID != "internal-review" ||
		!slices.Equal(decoded.NodeFlow.ActivityDependencies, dependencies) {
		t.Fatalf("pinning must retain authored dependencies after hiding resource links: %+v", decoded.NodeFlow)
	}
}
