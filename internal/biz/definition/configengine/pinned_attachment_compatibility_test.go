package configengine

import (
	"encoding/json"
	"testing"
)

func TestPinnedAttachmentReachabilityAfterParallelReturn(t *testing.T) {
	for _, tc := range []struct {
		name              string
		returnTarget      string
		fallbackFeedsJoin bool
		wantReachable     bool
	}{
		{name: "independent return preserves skipped attachment branch", returnTarget: "y"},
		{name: "return to shared ancestor reopens attachment branch", returnTarget: "start", wantReachable: true},
		{name: "retained selected path enables a subsequent return", returnTarget: "y", fallbackFeedsJoin: true, wantReachable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := ProjectNodeFlow{
				StartNodeID: "start", InProgressStatusID: "progress", CompletedStatusID: "done",
				Nodes: []ProjectWorkflowNode{
					{ID: "start", Name: "Start", Completion: "any", RoleIDs: []string{"reviewer"}},
					{ID: "x", Name: "X", Completion: "any", RoleIDs: []string{"reviewer"}},
					{ID: "y", Name: "Y", Completion: "any", RoleIDs: []string{"reviewer"}},
					{ID: "proof", Name: "Required attachment", Completion: "any", RoleIDs: []string{"reviewer"}, FormID: "proof-form"},
					{ID: "fallback", Name: "Fallback", Completion: "any", RoleIDs: []string{"reviewer"}},
					{ID: "r", Name: "R", Completion: "any", RoleIDs: []string{"reviewer"}, ReturnToNodeIDs: []string{tc.returnTarget}},
					{ID: "join", Name: "Join", Completion: "any", RoleIDs: []string{"reviewer"}, ReturnToNodeIDs: []string{"x"}},
				},
				Edges: []ProjectNodeEdge{
					{From: "start", To: "x"}, {From: "start", To: "y"},
					{From: "x", To: "proof", Condition: &ProjectNodeCondition{FieldID: "route", Equals: json.RawMessage("true")}},
					{From: "x", To: "fallback", Otherwise: true}, {From: "proof", To: "join"},
					{From: "y", To: "r"}, {From: "r", To: "join"},
				},
			}
			if tc.fallbackFeedsJoin {
				flow.Edges = append(flow.Edges, ProjectNodeEdge{From: "fallback", To: "join"})
			}
			if err := normalizeProjectNodeFlowDraft(&flow); err != nil {
				t.Fatal(err)
			}
			workflow := ProjectWorkflow{
				InitialStatusID: "todo",
				Statuses: []WorkflowStatus{
					{ID: "todo", Category: "todo"},
					{ID: "progress", Category: "in_progress"},
					{ID: "done", Category: "done"},
				},
				NodeFlow: &flow,
			}
			if _, err := validateProjectNodeFlowGraph(workflow, TemplatePublicationLocation{}); err != nil {
				t.Fatal(err)
			}
			graph := compileRecordNodeGraph(flow)
			nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
			state := newRecordNodeState(flow)
			current := state.CurrentAttempts()
			now := nodeActionTime()
			requireState := func(id, want string) int {
				t.Helper()
				index, exists := current[id]
				if !exists || state.Attempts[index].State != want {
					t.Fatalf("expected %s in state %s, got %+v", id, want, state.Attempts)
				}
				return index
			}
			confirm := func(id string, route json.RawMessage) {
				t.Helper()
				index := requireState(id, nodeActive)
				finishRecordNodeAttempt(&state.Attempts[index], graph.Outgoing[id], map[string]json.RawMessage{"route": route}, now)
				graph.AdvanceWithStartGate(&state, current, now, nil)
			}
			tryReturn := func(from, target string) error {
				t.Helper()
				index := requireState(from, nodeActive)
				if err := graph.MarkReturn(&state, current, index, nodes[from], "reviewer", RecordNodeActionInput{TargetNodeID: target}); err != nil {
					return err
				}
				graph.InvalidateReturnPath(&state, current, target, now)
				graph.AdvanceWithStartGate(&state, current, now, nil)
				return nil
			}

			confirm("start", nil)
			confirm("x", json.RawMessage("false"))
			confirm("fallback", nil)
			confirm("y", nil)
			xAttempt := requireState("x", nodeCompleted)
			proofAttempt := requireState("proof", nodeSkipped)
			requireState("r", nodeActive)
			if got := pinnedNodeAttachmentFormReachable(flow, state, map[string]bool{"proof-form": true}); got != tc.wantReachable {
				t.Errorf("pinned attachment reachability = %t, want %t", got, tc.wantReachable)
			}

			// Verify each expected result using the transitions the runtime accepts.
			if err := tryReturn("r", tc.returnTarget); err != nil {
				t.Fatal(err)
			}
			if tc.returnTarget == "start" {
				confirm("start", nil)
			} else {
				if requireState("x", nodeCompleted) != xAttempt || requireState("proof", nodeSkipped) != proofAttempt {
					t.Fatal("returning Y reset an independent branch")
				}
				confirm("y", nil)
				confirm("r", nil)
				err := tryReturn("join", "x")
				if !tc.wantReachable {
					if err == nil {
						t.Fatal("join returned to X without a retained selected path")
					}
					confirm("join", nil)
					if got := state.Status(recordFlowSnapshot{InitialStatusID: "todo", NodeFlow: &flow}, current); got != "done" {
						t.Fatalf("workflow did not finish without the skipped form: %s", got)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			confirm("x", json.RawMessage("true"))
			if requireState("proof", nodeActive) == proofAttempt {
				t.Fatal("the newly selected attachment branch reused its skipped attempt")
			}
		})
	}
}
