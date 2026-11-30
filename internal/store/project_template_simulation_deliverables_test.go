package store

import (
	"encoding/json"
	"testing"
)

func TestTemplateSimulationChecksGeneratedDeliverables(t *testing.T) {
	plan := func(bindingID string) *SpacePlanDeliverables {
		return &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{{
			ID: bindingID, TargetTypeID: "evidence", Title: "验收交付物", RequireCompletion: true,
		}}}
	}
	definition := SpaceConfiguration{
		Types: []SpaceType{{ID: "task", Name: "任务", IsTask: true, PlanDeliverables: plan("task-evidence"),
			RoleIDs: []string{"reviewer"}, WorkflowIDs: []string{"node-flow", "status-flow"}, DefaultWorkflowID: "node-flow"},
			{ID: "evidence", Name: "交付物"}},
		Roles: []SpaceRole{{ID: "reviewer", Name: "评审人", Multiple: true}},
		Workflows: []SpaceWorkflow{
			{ID: "node-flow", InitialStatusID: "todo", Statuses: defaultWorkflow().Statuses,
				NodeFlow: &SpaceNodeFlow{StartNodeID: "review", InProgressStatusID: "in_progress", CompletedStatusID: "done",
					Nodes: []SpaceWorkflowNode{{ID: "review", Name: "评审", Completion: "all", RoleIDs: []string{"reviewer"}, PlanDeliverables: plan("node-evidence")}}}},
			{ID: "status-flow", InitialStatusID: "todo", Statuses: []WorkflowStatus{
				{ID: "todo", Name: "待处理", Category: "todo"}, {ID: "done", Name: "已完成", Category: "done"},
			}, Transitions: []SpaceWorkflowTransition{{From: "todo", To: "done"}, {From: "done", To: "todo"}}},
		},
	}
	contents := projectTemplateContents{config: ProjectConfig{Types: []Type{{ID: "task"}}}, release: &SpaceRelease{Configuration: definition}}
	run := func(input TemplateSimulationInput) TemplateSimulationResult {
		t.Helper()
		result, err := replayTemplateSimulation(t.Context(), nil, "tenant", "space", contents, input)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	input := TemplateSimulationInput{DraftRevision: 1, TypeID: "task", RoleAssignments: map[string][]string{"reviewer": {"alice", "bob"}},
		Steps: []TemplateSimulationStep{{ActorID: "alice", Action: "confirm", NodeID: "review"}, {ActorID: "bob", Action: "confirm", NodeID: "review"}}}
	assertFinalVoteBlocked := func(result TemplateSimulationResult) {
		t.Helper()
		if len(result.Steps) != 2 || !result.Steps[0].Accepted || result.Steps[1].Accepted ||
			result.Steps[1].Issue == nil || result.Steps[1].Issue.Code != "plan_deliverable_incomplete" || result.Status != "todo" {
			t.Fatalf("expected only the final vote to be blocked: %+v", result)
		}
		if len(result.NodeFlow.Attempts) != 1 || len(result.NodeFlow.Attempts[0].Votes) != 1 || result.NodeFlow.Attempts[0].State != nodeActive {
			t.Fatalf("blocked final vote modified the node: %+v", result.NodeFlow)
		}
	}
	input.CompletedTaskDeliverableIDs = []string{"task-evidence"}
	assertFinalVoteBlocked(run(input))
	input.CompletedTaskDeliverableIDs = nil
	input.CompletedNodeDeliverableIDs = map[string][]string{"review": {"node-evidence"}}
	assertFinalVoteBlocked(run(input))
	input.CompletedTaskDeliverableIDs = []string{"task-evidence"}
	if result := run(input); result.Status != "done" || !result.Steps[1].Accepted {
		t.Fatalf("all simulated node and task deliverables were complete: %+v", result)
	}

	invalid := input
	invalid.CompletedNodeDeliverableIDs = map[string][]string{"review": {"task-evidence"}}
	_, err := replayTemplateSimulation(t.Context(), nil, "tenant", "space", contents, invalid)
	if issue := templateSimulationIssue(err); issue == nil || issue.Code != "invalid_template_simulation_deliverables" {
		t.Fatalf("simulated bindings must belong to the selected activity: %v", err)
	}
	invalid.CompletedTaskDeliverableIDs = []string{"task-evidence", "task-evidence"}
	if issue := templateSimulationIssue(validateTemplateSimulationDeliverableInput(invalid)); issue == nil || issue.Code != "invalid_template_simulation_deliverables" {
		t.Fatalf("duplicate sample binding should be rejected: %+v", issue)
	}

	input.WorkflowID = "status-flow"
	input.CompletedNodeDeliverableIDs = nil
	input.CompletedTaskDeliverableIDs = nil
	input.Steps = []TemplateSimulationStep{{ActorID: "alice", Action: "transition", TargetStatusID: "done"}}
	if result := run(input); result.Status != "todo" || result.Steps[0].Issue == nil || result.Steps[0].Issue.Code != "plan_deliverable_incomplete" {
		t.Fatalf("status workflow failed to block completion: %+v", result)
	}
	input.CompletedTaskDeliverableIDs = []string{"task-evidence"}
	if result := run(input); result.Status != "done" || !result.Steps[0].Accepted {
		t.Fatalf("status workflow did not complete after sample evidence was supplied: %+v", result)
	}

	contents.release.Configuration.Workflows[1].InitialStatusID = "done"
	input.Steps = nil
	input.CompletedTaskDeliverableIDs = nil
	if result := run(input); result.Status != "" || result.CreationIssue == nil || result.CreationIssue.Code != "plan_deliverable_incomplete" {
		t.Fatalf("direct creation in a completed task status ignored its required deliverable: %+v", result)
	}
	input.CompletedTaskDeliverableIDs = []string{"task-evidence"}
	if result := run(input); result.Status != "done" || result.CreationIssue != nil {
		t.Fatalf("direct task creation rejected completed sample evidence: %+v", result)
	}

	contents.release.Configuration.Fields = []SpaceField{{ID: "summary", Key: "summary", Name: "摘要", Kind: "text"}}
	contents.release.Configuration.Types[0].FieldBindings = []SpaceFieldBinding{{FieldID: "summary", Required: true}}
	input.CompletedNodeDeliverableIDs = map[string][]string{"review": {"node-evidence"}}
	if result := run(input); result.CreationIssue == nil || result.CreationIssue.Code != "required_field" {
		t.Fatalf("unrelated node sample must not mask the source creation issue: %+v", result)
	}
}

func TestTemplateSimulationAutomaticallyCompletesDeliverableNodes(t *testing.T) {
	plan := func(required string) *SpacePlanDeliverables {
		return &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{
			{ID: required, TargetTypeID: "evidence", Title: "必需交付物", RequireCompletion: true},
			{ID: "optional", TargetTypeID: "evidence", Title: "可选交付物"},
		}}
	}
	flow := &SpaceNodeFlow{StartNodeID: "prepare", InProgressStatusID: "in_progress", CompletedStatusID: "done",
		Nodes: []SpaceWorkflowNode{
			{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"reviewer"}},
			{ID: "proof", Name: "凭证齐备", Completion: automaticNodeCompletion, AutoCompleteOnDeliverables: true, PlanDeliverables: plan("proof-evidence")},
			{ID: "review", Name: "评审", Completion: "any", RoleIDs: []string{"reviewer"}},
			{ID: "handoff", Name: "交付齐备", Completion: automaticNodeCompletion, AutoCompleteOnDeliverables: true, PlanDeliverables: plan("handoff-evidence")},
		}, Edges: []SpaceNodeEdge{{From: "prepare", To: "proof"}, {From: "prepare", To: "review"}, {From: "proof", To: "handoff"}},
		ActivityDependencies: []SpaceNodeActivityDependency{{TargetNodeID: "proof", PredecessorNodeID: "review", Kind: taskDependencyFinishToFinish}},
	}
	definition := SpaceConfiguration{
		Types: []SpaceType{
			{ID: "task", Name: "任务", IsTask: true, PlanDeliverables: plan("task-evidence"), RoleIDs: []string{"reviewer"},
				WorkflowIDs: []string{"node-flow"}, DefaultWorkflowID: "node-flow"},
			{ID: "evidence", Name: "交付物"},
		},
		Roles:     []SpaceRole{{ID: "reviewer", Name: "评审人"}},
		Workflows: []SpaceWorkflow{{ID: "node-flow", InitialStatusID: "todo", Statuses: defaultWorkflow().Statuses, NodeFlow: flow}},
	}
	contents := projectTemplateContents{config: ProjectConfig{Types: []Type{{ID: "task"}}}, release: &SpaceRelease{Configuration: definition}}
	input := TemplateSimulationInput{DraftRevision: 1, TypeID: "task", RoleAssignments: map[string][]string{"reviewer": {"alice"}},
		CompletedNodeDeliverableIDs: map[string][]string{"proof": {"proof-evidence"}, "handoff": {"handoff-evidence"}}}
	run := func() TemplateSimulationResult {
		t.Helper()
		result, err := replayTemplateSimulation(t.Context(), nil, "tenant", "space", contents, input)
		if err != nil || result.CreationIssue != nil {
			t.Fatalf("replay failed: %+v %v", result.CreationIssue, err)
		}
		return result
	}
	assertNode := func(result TemplateSimulationResult, id, state string, votes int) {
		t.Helper()
		for _, node := range result.NodeFlow.Nodes {
			if node.NodeID == id {
				if node.State != state || len(node.ConfirmedMemberIDs) != votes {
					t.Fatalf("expected %s to be %s with %d confirmations, got %+v", id, state, votes, node)
				}
				return
			}
		}
		t.Fatalf("missing node %s", id)
	}
	assertNode(run(), "proof", nodeInactive, 0)
	input.Steps = []TemplateSimulationStep{{ActorID: "alice", Action: recordNodeOverrideAction, NodeID: "prepare", Reason: "代确认"}}
	override := run()
	if len(override.Steps) != 1 || override.Steps[0].Issue == nil || override.Steps[0].Issue.Code != "invalid_node_action" {
		t.Fatalf("simulation accepted an unsupported override action: %+v", override.Steps)
	}
	assertNode(override, "prepare", nodeActive, 0)
	input.Steps = []TemplateSimulationStep{{ActorID: "alice", Action: "confirm", NodeID: "prepare"}}
	assertNode(run(), "proof", nodeActive, 0)
	input.Steps = append(input.Steps, TemplateSimulationStep{ActorID: "alice", Action: "confirm", NodeID: "review"})
	result := run()
	if result.Status != "in_progress" || len(result.Steps) != 2 || !result.Steps[1].Accepted {
		t.Fatalf("the task gate must preserve the review while holding final completion: %+v", result)
	}
	assertNode(result, "proof", nodeCompleted, 0)
	assertNode(result, "handoff", nodeActive, 0)
	input.CompletedTaskDeliverableIDs = []string{"task-evidence"}
	result = run()
	if result.Status != "done" || len(result.Steps) != 2 || result.Steps[1].Status != "done" {
		t.Fatalf("the proof chain should complete after the review and all required evidence: %+v", result)
	}
	assertNode(result, "handoff", nodeCompleted, 0)
	input.CompletedNodeDeliverableIDs["proof"] = []string{"optional"}
	assertNode(run(), "proof", nodeActive, 0)
	input.Steps = append(input.Steps, TemplateSimulationStep{ActorID: "alice", Action: "confirm", NodeID: "proof"})
	if result := run(); len(result.Steps) != 3 || result.Steps[2].Issue == nil || result.Steps[2].Issue.Code != "node_automatic_completion_required" {
		t.Fatalf("manual confirmation must not advance a proof-triggered node: %+v", result.Steps)
	}

	flow.StartNodeID = "proof"
	flow.Nodes, flow.Edges, flow.ActivityDependencies = flow.Nodes[1:2], nil, nil
	input.Steps = nil
	input.CompletedNodeDeliverableIDs = map[string][]string{"proof": {"proof-evidence"}}
	if result := run(); result.Status != "done" || len(result.Steps) != 0 {
		t.Fatalf("the sample should auto-complete the initial node after creation: %+v", result)
	}

	contents.release.Configuration.Fields = []SpaceField{{ID: "needs-proof", Key: "needs-proof", Name: "需要凭证", Kind: "boolean"}}
	contents.release.Configuration.Types[0].FieldBindings = []SpaceFieldBinding{{FieldID: "needs-proof"}}
	flow.Nodes[0].PlanDeliverables.Generate[0].Conditions = []SpaceNodeCondition{{FieldID: "needs-proof", Equals: json.RawMessage(`true`)}}
	for _, scenario := range []struct {
		name          string
		creationValue json.RawMessage
		completed     map[string][]string
		wantState     string
	}{
		{name: "no creation value or proof sample", wantState: nodeCompleted},
		{name: "false creation value and empty proof map", creationValue: json.RawMessage(`false`), completed: map[string][]string{}, wantState: nodeCompleted},
		{name: "matching creation value without proof", creationValue: json.RawMessage(`true`), wantState: nodeActive},
		{name: "matching creation value with proof", creationValue: json.RawMessage(`true`), completed: map[string][]string{"proof": {"proof-evidence"}}, wantState: nodeCompleted},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			input.Values = nil
			if scenario.creationValue != nil {
				input.Values = map[string]json.RawMessage{"needs-proof": scenario.creationValue}
			}
			input.CompletedNodeDeliverableIDs = scenario.completed
			result, err := replayTemplateSimulation(t.Context(), nil, "tenant", "space", contents, input)
			if err != nil || result.CreationIssue != nil || result.NodeFlow == nil || len(result.NodeFlow.Nodes) != 1 {
				t.Fatalf("could not create the sample: %+v %v", result, err)
			}
			if node := result.NodeFlow.Nodes[0]; node.NodeID != "proof" || node.State != scenario.wantState || len(node.ConfirmedMemberIDs) != 0 {
				t.Fatalf("want proof to be %s with no confirmations, got %+v", scenario.wantState, node)
			}
		})
	}
}

func TestTemplateSimulationRescansAfterAutomaticCompletion(t *testing.T) {
	nodes := []SpaceWorkflowNode{{ID: "prepare", Completion: "any"}}
	var edges []SpaceNodeEdge
	completed := make(map[string][]string)
	for _, id := range []string{"proof-a", "proof-b", "proof-c"} {
		nodes = append(nodes, SpaceWorkflowNode{ID: id, Completion: automaticNodeCompletion, AutoCompleteOnDeliverables: true,
			PlanDeliverables: &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{{ID: id, RequireCompletion: true}}}})
		edges = append(edges, SpaceNodeEdge{From: "prepare", To: id})
		completed[id] = []string{id}
	}
	definition := SpaceNodeFlow{StartNodeID: "prepare", InProgressStatusID: "in_progress", CompletedStatusID: "done",
		Nodes: nodes, Edges: edges, ActivityDependencies: []SpaceNodeActivityDependency{
			{TargetNodeID: "proof-a", PredecessorNodeID: "proof-b", Kind: taskDependencyFinishToFinish},
		}}
	flow := recordFlowSnapshot{InitialStatusID: "todo", NodeFlow: &definition}
	graph := compileRecordNodeGraph(definition)
	state := newRecordNodeState(definition)
	current := state.currentAttempts()
	now := nodeActionTime()
	state.Attempts[0].finish(graph.outgoing["prepare"], nil, now)
	graph.advanceWithStartGate(&state, current, now, nil)
	record := Record{Workflow: defaultWorkflow(), Status: "in_progress"}
	advanceTemplateSimulationDeliverableNodes(&record, flow, &state, templateSimulationDeliverables{taskBlock: planDeliverableIncomplete(), nodesCompleted: completed})
	if record.Status != "in_progress" {
		t.Fatalf("task with incomplete evidence reached %s", record.Status)
	}
	current = state.currentAttempts()
	for id, want := range map[string]string{"proof-a": nodeCompleted, "proof-b": nodeCompleted, "proof-c": nodeActive} {
		index, exists := current[id]
		if !exists {
			t.Fatalf("missing current attempt for %s", id)
		}
		attempt := state.Attempts[index]
		if attempt.State != want || len(attempt.Votes) != 0 {
			t.Fatalf("expected %s to be %s with zero votes, got %+v", id, want, attempt)
		}
	}
}
