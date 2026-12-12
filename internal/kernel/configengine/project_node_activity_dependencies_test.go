package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestProjectNodeActivityDependenciesPublication(t *testing.T) {
	fs := ProjectNodeActivityDependency{TargetNodeID: "parallel", PredecessorNodeID: "review", Kind: taskDependencyFinishToStart}
	ff := ProjectNodeActivityDependency{TargetNodeID: "final", PredecessorNodeID: "review", Kind: taskDependencyFinishToFinish}
	for _, scenario := range []struct {
		name         string
		dependencies []ProjectNodeActivityDependency
		code         string
		target       string
	}{
		{name: "independent gates between branches", dependencies: []ProjectNodeActivityDependency{fs, ff}},
		{name: "missing target", dependencies: []ProjectNodeActivityDependency{{TargetNodeID: "absent", PredecessorNodeID: "review", Kind: fs.Kind}},
			code: "invalid_project_node_activity_dependency", target: "absent"},
		{name: "missing predecessor", dependencies: []ProjectNodeActivityDependency{{TargetNodeID: "review", PredecessorNodeID: "absent", Kind: fs.Kind}},
			code: "invalid_project_node_activity_dependency", target: "review"},
		{name: "self dependency", dependencies: []ProjectNodeActivityDependency{{TargetNodeID: "review", PredecessorNodeID: "review", Kind: fs.Kind}},
			code: "invalid_project_node_activity_dependency", target: "review"},
		{name: "duplicate pair of different kinds", dependencies: []ProjectNodeActivityDependency{fs, {TargetNodeID: "parallel", PredecessorNodeID: "review", Kind: ff.Kind}},
			code: "invalid_project_node_activity_dependency", target: "parallel"},
		{name: "cycle against native workflow", dependencies: []ProjectNodeActivityDependency{{TargetNodeID: "start", PredecessorNodeID: "final", Kind: ff.Kind}},
			code: "project_node_activity_dependency_cycle", target: "start"},
		{name: "cycle through an earlier preset and native workflow", dependencies: []ProjectNodeActivityDependency{fs, {TargetNodeID: "review", PredecessorNodeID: "final", Kind: ff.Kind}},
			code: "project_node_activity_dependency_cycle", target: "review"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			flow := ProjectNodeFlow{StartNodeID: "start", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []ProjectWorkflowNode{
					{ID: "start", Name: "开始", RoleIDs: []string{"owner"}},
					{ID: "review", Name: "审核", RoleIDs: []string{"owner"}},
					{ID: "parallel", Name: "并行", RoleIDs: []string{"owner"}},
					{ID: "final", Name: "完成", RoleIDs: []string{"owner"}},
				},
				Edges: []ProjectNodeEdge{
					{From: "start", To: "review"}, {From: "start", To: "parallel"}, {From: "parallel", To: "final"},
				},
				ActivityDependencies: scenario.dependencies,
			}
			config := ProjectDefinition{Roles: []ProjectRoleDefinition{{ID: "owner", Name: "负责人"}}, Workflows: []ProjectWorkflow{{
				ID: "delivery", Name: "交付", InitialStatusID: "todo", NodeFlow: &flow,
				Statuses: []WorkflowStatus{
					{ID: "todo", Name: "待开始", Category: "todo"},
					{ID: "active", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
			}}}
			if err := normalizeProjectNodeFlowDraft(&flow); err != nil {
				t.Fatalf("draft must allow repairing reference and graph issues: %v", err)
			}
			var issue *Error
			var location TemplatePublicationLocation
			visitProjectPublicationIssues(config, func(err error, at TemplatePublicationLocation) bool {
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

func TestProjectNodeActivityDependencyDraftShape(t *testing.T) {
	linked, unlinked := true, false
	dependencies := []ProjectNodeActivityDependency{
		{TargetNodeID: "target", PredecessorNodeID: "previous", Kind: taskDependencyFinishToStart, ScheduleLinked: &linked},
		{TargetNodeID: "another", PredecessorNodeID: "previous", Kind: taskDependencyFinishToFinish, ScheduleLinked: &unlinked},
	}
	flow := ProjectNodeFlow{ActivityDependencies: dependencies}
	if err := normalizeProjectNodeFlowDraft(&flow); err != nil {
		t.Fatal(err)
	}
	if flow.ActivityDependencies[0].ScheduleLinked != nil || dependencies[0].ScheduleLinked != &linked {
		t.Fatal("explicit true should normalize to the omitted default on a copy")
	}
	if got := flow.ActivityDependencies[1].ScheduleLinked; got == nil || *got || got == &unlinked {
		t.Fatal("explicit false should survive on a copy")
	}

	for _, dependencies := range [][]ProjectNodeActivityDependency{
		{{TargetNodeID: "target", PredecessorNodeID: "bad:id", Kind: taskDependencyFinishToStart}},
		{{TargetNodeID: "target", PredecessorNodeID: "previous", Kind: "start_to_start"}},
		make([]ProjectNodeActivityDependency, 251),
	} {
		var issue *Error
		err := normalizeProjectNodeFlowDraft(&ProjectNodeFlow{ActivityDependencies: dependencies})
		if !errors.As(err, &issue) || issue.Code != "invalid_project_node_activity_dependency" {
			t.Fatalf("invalid dependency draft shape accepted or returned wrong error: %v", err)
		}
	}
}

func TestProjectNodeActivityDependenciesSurvivePinnedResourceRedaction(t *testing.T) {
	dependencies := []ProjectNodeActivityDependency{{TargetNodeID: "gate", PredecessorNodeID: "review", Kind: taskDependencyFinishToStart}}
	definition := ProjectNodeFlow{
		Nodes: []ProjectWorkflowNode{{ID: "review", ResourceID: "internal-review"}, {ID: "gate"}}, ActivityDependencies: dependencies,
	}
	config := ProjectDefinition{Workflows: []ProjectWorkflow{{ID: "delivery", NodeFlow: &definition}}}
	kind := ProjectWorkItemType{WorkflowIDs: []string{"delivery"}}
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
