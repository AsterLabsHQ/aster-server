package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestTemplateSimulationUsesIndependentNodeAssignees(t *testing.T) {
	flow := recordFlowSnapshot{InitialStatusID: "todo", NodeFlow: &ProjectNodeFlow{
		StartNodeID: "intake", InProgressStatusID: "doing", CompletedStatusID: "done",
		Nodes: []ProjectWorkflowNode{
			{ID: "intake", Completion: "any", AssigneeMode: NodeAssigneeModeDirect},
			{ID: "review", Completion: "all", AssigneeMode: NodeAssigneeModeRoleScope, RoleIDs: []string{"reviewers"}},
		},
		Edges: []ProjectNodeEdge{{From: "intake", To: "review"}},
	}}
	roles := map[string][]string{"reviewers": {"alice", "bob", "excluded"}}
	assignments := map[string][]string{"intake": {"outsider"}, "review": {"alice", "bob"}}
	assertNodeAssigneeModeError(t, validateTemplateSimulationNodeAssignees(flow.NodeFlow, roles, assignments), "")
	assertNodeAssigneeModeError(t, validateTemplateSimulationNodeAssignees(flow.NodeFlow, roles,
		map[string][]string{"review": {"outsider"}}), "invalid_template_simulation_node_assignees")
	record := Record{Revision: 1, Status: flow.InitialStatusID, RoleAssignments: roles}
	state := newRecordNodeState(*flow.NodeFlow)
	confirm := func(node, member string) error {
		return templateSimulationNodeStep(&record, flow, nil, nil, &state,
			TemplateSimulationStep{Action: "confirm", ActorID: member, NodeID: node}, assignments[node], templateSimulationDeliverables{})
	}
	assertNodeAssigneeModeError(t, confirm("intake", "alice"), "node_assignee_required")
	assertNodeAssigneeModeError(t, confirm("intake", "outsider"), "")
	assertNodeAssigneeModeError(t, confirm("review", "excluded"), "node_assignee_required")
	assertNodeAssigneeModeError(t, confirm("review", "alice"), "")
	if state.Attempts[1].State != nodeActive {
		t.Fatal("a single vote completed a node assigned to two members")
	}
	assertNodeAssigneeModeError(t, confirm("review", "bob"), "")
	if record.Status != "done" {
		t.Fatalf("assigned members failed to complete their node: status=%s", record.Status)
	}
}

func TestTemplateSimulationReplaysNodeConfirmationAndReturn(t *testing.T) {
	choice := Field{ID: "complex", Kind: "boolean", Required: true}
	flow := recordFlowSnapshot{
		InitialStatusID: "todo",
		Forms:           map[string]*RecordTransitionForm{"review": {ID: "review", Fields: []Field{choice}}},
		NodeFlow: &ProjectNodeFlow{
			StartNodeID: "review", InProgressStatusID: "doing", CompletedStatusID: "done",
			Nodes: []ProjectWorkflowNode{
				{ID: "review", Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"lead", "reviewer"}, FormID: "review", RequireActualWorkTime: true},
				{ID: "strict", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"review"}},
				{ID: "basic", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"reviewer"}},
			},
			Edges: []ProjectNodeEdge{
				{From: "review", To: "strict", Condition: &ProjectNodeCondition{FieldID: choice.ID, Equals: json.RawMessage("true")}},
				{From: "review", To: "basic", Otherwise: true},
			},
		},
	}
	record := Record{Revision: 1, Status: flow.InitialStatusID, Values: map[string]json.RawMessage{},
		RoleAssignments: map[string][]string{"lead": {"alice"}, "reviewer": {"bob"}}}
	state := newRecordNodeState(*flow.NodeFlow)
	fields := map[string]Field{choice.ID: choice}
	apply := func(step TemplateSimulationStep) {
		t.Helper()
		if err := templateSimulationNodeStep(&record, flow, fields, nil, &state, step, nil, templateSimulationDeliverables{}); err != nil {
			t.Fatalf("%+v: %v", step, err)
		}
	}
	reject := func(step TemplateSimulationStep, code string) {
		t.Helper()
		before, err := json.Marshal([]any{record, state})
		if err != nil {
			t.Fatal(err)
		}
		var issue *Error
		if err := templateSimulationNodeStep(&record, flow, fields, nil, &state, step, nil, templateSimulationDeliverables{}); !errors.As(err, &issue) || issue.Code != code {
			t.Fatalf("%+v: got %v, want %s", step, err, code)
		}
		after, err := json.Marshal([]any{record, state})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(before, after) {
			t.Fatalf("rejected action changed state\nbefore: %s\nafter: %s", before, after)
		}
	}
	first := TemplateSimulationStep{Action: "confirm", ActorID: "alice", NodeID: "review"}
	last := TemplateSimulationStep{Action: "confirm", ActorID: "bob", NodeID: "review"}
	badActor := first
	badActor.ActorID = "outsider"
	reject(badActor, "node_role_required")
	early := first
	early.Values = map[string]json.RawMessage{choice.ID: json.RawMessage("true")}
	reject(early, "node_values_requires_completion")
	apply(first)
	reject(first, "node_already_confirmed")
	reject(last, "transition_required_field")
	last.Values = early.Values
	reject(last, "node_work_time_required")
	last.WorkTimeRegistered = true
	apply(last)
	current := state.CurrentAttempts()
	if record.Status != "doing" || state.Attempts[current["strict"]].State != nodeActive || state.Attempts[current["basic"]].State != nodeSkipped {
		t.Fatalf("review did not take the selected path: %+v", state)
	}

	apply(TemplateSimulationStep{Action: "return", ActorID: "alice", NodeID: "strict", TargetNodeID: "review", Reason: "重新核对"})
	current = state.CurrentAttempts()
	reopened := state.Attempts[current["review"]]
	if record.Status != "todo" || reopened.Attempt != 2 || len(reopened.Votes) != 0 || state.Attempts[0].InvalidatedAt == nil {
		t.Fatalf("return did not replace the review attempt: %+v", state)
	}
	apply(first)
	last.Values = map[string]json.RawMessage{choice.ID: json.RawMessage("false")}
	last.WorkTimeRegistered = false
	reject(last, "node_work_time_required")
	last.WorkTimeRegistered = true
	apply(last)
	current = state.CurrentAttempts()
	if state.Attempts[current["basic"]].State != nodeActive || state.Attempts[current["strict"]].State != nodeSkipped {
		t.Fatalf("second review did not take the fallback path: %+v", state)
	}
	apply(TemplateSimulationStep{Action: "confirm", ActorID: "bob", NodeID: "basic"})
	if record.Status != "done" || record.Revision != 7 {
		t.Fatalf("simulation did not finish at the correct revision: %+v", record)
	}
}

func TestTemplateSimulationUsesSubmissionOnlyValuesForBranch(t *testing.T) {
	field := Field{ID: "flag", Kind: "boolean", Required: true}
	flow := recordFlowSnapshot{InitialStatusID: "todo", Forms: map[string]*RecordTransitionForm{
		"review": {ID: "review", Fields: []Field{{ID: field.ID, Kind: field.Kind}}},
	}, NodeFlow: &ProjectNodeFlow{StartNodeID: "review", InProgressStatusID: "doing", CompletedStatusID: "done",
		Nodes: []ProjectWorkflowNode{
			{ID: "review", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"reviewer"}, FormID: "review"},
			{ID: "match", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"reviewer"}},
			{ID: "fallback", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"reviewer"}},
		}, Edges: []ProjectNodeEdge{
			{From: "review", To: "match", Condition: &ProjectNodeCondition{FieldID: field.ID, Equals: json.RawMessage("true")}},
			{From: "review", To: "fallback", Otherwise: true},
		},
	}}
	record := Record{Revision: 1, Status: flow.InitialStatusID, Values: map[string]json.RawMessage{field.ID: json.RawMessage("true")},
		RoleAssignments: map[string][]string{"reviewer": {"sample"}}}
	state := newRecordNodeState(*flow.NodeFlow)
	err := templateSimulationNodeStep(&record, flow, map[string]Field{field.ID: field}, nil, &state, TemplateSimulationStep{
		Action: "confirm", ActorID: "sample", NodeID: "review", Values: map[string]json.RawMessage{field.ID: json.RawMessage("null")},
	}, nil, templateSimulationDeliverables{})
	if err != nil {
		t.Fatal(err)
	}
	if string(record.Values[field.ID]) != "true" || !slices.Equal(state.Attempts[0].SelectedSuccessorIDs, []string{"fallback"}) {
		t.Fatalf("required value and branch submission were not independently preserved: values=%+v state=%+v", record.Values, state)
	}
}

func TestTemplateSimulationHonorsAuthoredNodeDependencies(t *testing.T) {
	flow := recordFlowSnapshot{InitialStatusID: "todo", NodeFlow: &ProjectNodeFlow{
		StartNodeID: "start", InProgressStatusID: "doing", CompletedStatusID: "done",
		Nodes: []ProjectWorkflowNode{
			{ID: "start", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"role"}},
			{ID: "verify", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"role"}},
			{ID: "review", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"role"}},
			{ID: "release", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"role"}},
		},
		Edges: []ProjectNodeEdge{{From: "start", To: "verify"}, {From: "start", To: "review"}, {From: "start", To: "release"}},
		ActivityDependencies: []ProjectNodeActivityDependency{
			{TargetNodeID: "review", PredecessorNodeID: "verify", Kind: taskDependencyFinishToStart},
			{TargetNodeID: "release", PredecessorNodeID: "review", Kind: taskDependencyFinishToFinish},
		},
	}}
	record := Record{Revision: 1, Status: flow.InitialStatusID, RoleAssignments: map[string][]string{"role": {"member"}}}
	state := newRecordNodeState(*flow.NodeFlow)
	confirm := func(node string) error {
		return templateSimulationNodeStep(&record, flow, nil, nil, &state, TemplateSimulationStep{Action: "confirm", ActorID: "member", NodeID: node}, nil, templateSimulationDeliverables{})
	}
	check := func(node, expected string) {
		t.Helper()
		for _, row := range projectRecordNodeFlow(record, flow, state).Nodes {
			if row.NodeID == node && row.State == expected {
				return
			}
		}
		t.Fatalf("node %s did not enter %s: %+v", node, expected, state)
	}
	if err := confirm("start"); err != nil {
		t.Fatal(err)
	}
	check("review", nodeWaiting)
	check("release", nodeActive)
	var issue *Error
	if err := confirm("release"); !errors.As(err, &issue) || issue.Code != "plan_activity_predecessors_incomplete_for_finish" {
		t.Fatalf("premature completion returned %v", err)
	}
	if record.Revision != 2 || len(state.Attempts[state.CurrentAttempts()["release"]].Votes) != 0 {
		t.Fatalf("blocked confirmation changed the draft sample: %+v", state)
	}
	for _, node := range []string{"verify", "review", "release"} {
		check(node, nodeActive)
		if err := confirm(node); err != nil {
			t.Fatal(err)
		}
	}
	if record.Status != "done" {
		t.Fatalf("finished sample stayed %s", record.Status)
	}
}

func TestAutomaticNodeRejectsManualSimulation(t *testing.T) {
	automatic := recordFlowSnapshot{
		NodeFlow: &ProjectNodeFlow{
			StartNodeID: "start",
			Nodes:       []ProjectWorkflowNode{{ID: "start", Name: "start", Completion: automaticNodeCompletion, AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal}},
		},
		Roles: []ProjectRoleDefinition{{ID: "qa", Key: "qa"}},
	}
	opened := recordNodeState{Attempts: []RecordNodeAttempt{{NodeID: "start", Attempt: 1, State: nodeActive}}}
	err := templateSimulationNodeStep(&Record{}, automatic, nil, nil, &opened, TemplateSimulationStep{NodeID: "start", Action: "confirm"}, nil, templateSimulationDeliverables{})
	var issue *Error
	if !errors.As(err, &issue) || issue.Code != "node_automatic_completion_required" {
		t.Fatalf("got err %v, want node_automatic_completion_required", err)
	}
}

func TestTemplateSimulationDetailFormConditions(t *testing.T) {
	flag := Field{ID: "flag", Kind: "boolean"}
	note := Field{ID: "note", Kind: "text", Required: true}
	fields := map[string]Field{flag.ID: flag, note.ID: note}
	detail := &ProjectForm{
		ID: "detail", Context: "detail",
		Fields: []ProjectFormField{{
			FieldID:      note.ID,
			VisibleWhen:  &ProjectFormCondition{FieldID: flag.ID, Equals: json.RawMessage("true")},
			ReadOnlyWhen: &ProjectFormCondition{FieldID: flag.ID, Equals: json.RawMessage("true")},
		}},
	}
	flow := recordFlowSnapshot{
		InitialStatusID: "todo",
		Forms:           map[string]*RecordTransitionForm{"review": {ID: "review", Fields: []Field{flag, note}}},
		NodeFlow: &ProjectNodeFlow{
			StartNodeID: "review", InProgressStatusID: "doing", CompletedStatusID: "done",
			Nodes: []ProjectWorkflowNode{{ID: "review", Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal, RoleIDs: []string{"lead"}, FormID: "review"}},
		},
	}
	record := Record{
		Revision: 1, Status: "todo",
		Values:          map[string]json.RawMessage{flag.ID: json.RawMessage("false")},
		RoleAssignments: map[string][]string{"lead": {"alice"}},
	}
	state := newRecordNodeState(*flow.NodeFlow)
	// Trying to write a locked field while revealing it must fail.
	err := templateSimulationNodeStep(&record, flow, fields, detail, &state, TemplateSimulationStep{
		Action: "confirm", ActorID: "alice", NodeID: "review",
		Values: map[string]json.RawMessage{flag.ID: json.RawMessage("true"), note.ID: json.RawMessage(`"blocked"`)},
	}, nil, templateSimulationDeliverables{})
	var issue *Error
	if !errors.As(err, &issue) || issue.Code != "form_field_read_only" {
		t.Fatalf("locked node form write = %v, want form_field_read_only", err)
	}
	// A hidden required node form field may be omitted.
	if err := templateSimulationNodeStep(&record, flow, fields, detail, &state, TemplateSimulationStep{
		Action: "confirm", ActorID: "alice", NodeID: "review",
	}, nil, templateSimulationDeliverables{}); err != nil {
		t.Fatalf("hidden required node field blocked completion: %v", err)
	}
	if record.Status != "done" {
		t.Fatalf("status = %s, want done", record.Status)
	}
}
