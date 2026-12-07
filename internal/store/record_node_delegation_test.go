package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestBusinessLineNodeActionScope(t *testing.T) {
	for _, item := range []struct {
		role       string
		restricted bool
		allowed    bool
	}{
		{"", false, false},
		{"admin", false, true},
		{"admin", true, false},
		{"super_admin", false, true},
		{"super_admin", true, true},
	} {
		if got := canBusinessLineDelegateNodeAction(item.role, ProjectWorkflowNode{Restricted: item.restricted}); got != item.allowed {
			t.Errorf("role %q with restricted=%t has permission %t, want %t", item.role, item.restricted, got, item.allowed)
		}
	}
}

func TestBusinessLineNodeOverrideActionValidation(t *testing.T) {
	for _, item := range []struct {
		reason string
		target string
		valid  bool
	}{
		{"按变更记录处理", "", true},
		{strings.Repeat("字", 1000), "", true},
		{"", "", false},
		{strings.Repeat("字", 1001), "", false},
		{"按变更记录处理", "upstream", false},
	} {
		input := RecordNodeActionInput{
			Revision: RecordNodeRevision(strings.Repeat("a", 64)), Attempt: 2, Action: recordNodeOverrideAction, Reason: item.reason, TargetNodeID: item.target,
			Values: map[string]json.RawMessage{"proof": json.RawMessage(`"已验证"`)},
		}
		err := validateRecordNodeAction(input)
		var domain *Error
		if item.valid && err != nil || !item.valid && (!errors.As(err, &domain) || domain.Code != "invalid_node_confirmation_override") {
			t.Errorf("override validation with %d bytes and a target of %q returned %v", len(item.reason), item.target, err)
		}
	}
}

func TestBusinessLineNodeOverridePreservesRecordedVotes(t *testing.T) {
	now := nodeActionTime()
	attempt := RecordNodeAttempt{
		State: nodeActive,
		Votes: []RecordNodeVote{{MemberID: "existing-voter", ConfirmedAt: now}},
	}
	edges := []ProjectNodeEdge{
		{From: "review", To: "publish", Condition: &ProjectNodeCondition{FieldID: "approved", Equals: json.RawMessage("true")}},
		{From: "review", To: "revise", Otherwise: true},
	}
	finishRecordNodeAttempt(&attempt, edges, map[string]json.RawMessage{"approved": json.RawMessage("true")}, now)
	if attempt.State != nodeCompleted || attempt.ClosedAt == nil || !slices.Equal(attempt.SelectedSuccessorIDs, []string{"publish"}) {
		t.Fatalf("closing the attempt did not advance its selected branch: %+v", attempt)
	}
	if !slices.Equal(attempt.ConfirmedMembers(), []string{"existing-voter"}) {
		t.Fatalf("closing the attempt changed the voters: %+v", attempt.Votes)
	}
}

func TestBusinessLineDelegatedReturnPreservesRestrictedAttempts(t *testing.T) {
	graph := compileRecordNodeGraph(ProjectNodeFlow{
		StartNodeID: "start",
		Nodes: []ProjectWorkflowNode{
			{ID: "start"}, {ID: "target"}, {ID: "source"}, {ID: "parallel", Restricted: true}, {ID: "outside", Restricted: true},
		},
		Edges: []ProjectNodeEdge{
			{From: "start", To: "target"}, {From: "start", To: "outside"},
			{From: "target", To: "source"}, {From: "target", To: "parallel"},
		},
	})
	state := recordNodeState{Attempts: []RecordNodeAttempt{
		{NodeID: "start", State: nodeCompleted, SelectedSuccessorIDs: []string{"target", "outside"}},
		{NodeID: "target", State: nodeCompleted, SelectedSuccessorIDs: []string{"source", "parallel"}},
		{NodeID: "source", State: nodeActive},
		{NodeID: "parallel", State: nodeActive},
		{NodeID: "outside", State: nodeActive},
	}}
	current := state.currentAttempts()
	if !state.canReturn(current, "source", "target") {
		t.Fatal("fixture does not have a valid selected return path")
	}
	for _, stateToCheck := range []string{nodeActive, nodeCompleted} {
		state.Attempts[current["parallel"]].State = stateToCheck
		if graph.delegatedReturnAllowed(state, current, "target", businessLineNodeAdmin) {
			t.Errorf("return should preserve %s restricted parallel attempt", stateToCheck)
		}
		for _, unaffected := range []string{"", businessLineNodeSuperAdmin} {
			if !graph.delegatedReturnAllowed(state, current, "target", unaffected) {
				t.Errorf("delegated return restriction applied to role %q", unaffected)
			}
		}
	}
	for _, stateToCheck := range []string{nodeWaiting, nodeSkipped} {
		state.Attempts[current["parallel"]].State = stateToCheck
		if !graph.delegatedReturnAllowed(state, current, "target", businessLineNodeAdmin) {
			t.Errorf("non-active %s restricted attempt prevented return to an unrestricted target", stateToCheck)
		}
	}
	if graph.delegatedReturnAllowed(state, current, "parallel", businessLineNodeAdmin) {
		t.Error("ordinary delegation allowed a restricted return target")
	}
}
