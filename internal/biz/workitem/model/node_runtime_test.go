package model

import (
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRecordNodeHandlingMatchesConfirmation(t *testing.T) {
	node := configmodel.ProjectWorkflowNode{Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked}
	attempt := configmodel.RecordNodeAttempt{State: NodeActive, Attempt: 1}
	eligible := map[string]bool{"first": true, "second": true}
	input := RecordNodeActionInput{Action: "confirm", Attempt: 1}
	check := func(memberID, want string) {
		t.Helper()
		if got := RecordNodeHandlingState(attempt, node, memberID, eligible, nil, false, "", ""); got != want {
			t.Fatalf("%s handling = %q, want %q for %+v", memberID, got, want, attempt)
		}
		_, _, _, err := CheckRecordNodeConfirmation(attempt, node, memberID, eligible, input, false, time.Time{}, RecordNodeConclusionEvidence{})
		if want == MyWorkWaitingForOthers {
			if problem, ok := errs.As(err); !ok || problem.Code != "node_already_confirmed" {
				t.Fatalf("duplicate confirmation returned %v", err)
			}
		} else if err != nil {
			t.Fatalf("available confirmation returned %v", err)
		}
	}
	check("first", MyWorkWaitingForMe)
	ConfirmRecordNodeAttempt(&attempt, "first", false, false, input, nil, nil, nil, time.Time{})
	check("first", MyWorkWaitingForOthers)
	check("second", MyWorkWaitingForMe)
	attempt.Votes = append(attempt.Votes, configmodel.RecordNodeVote{MemberID: "departed"})
	check("first", MyWorkWaitingForOthers)
	if !InvalidateRecordNodeAttemptVotes(&attempt, "first") {
		t.Fatal("missing vote")
	}
	check("first", MyWorkWaitingForMe)

	// All votes can be in while a failed conclusion keeps the node open.
	node.Conclusion = &configmodel.ProjectNodeConclusion{
		RequirePass: true, Overall: NodeConclusionOverallRule, FallbackOptionID: "pass",
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "pass", Outcome: NodeConclusionPassed},
			{ID: "fail", Outcome: NodeConclusionFailed},
		},
		Rules: []configmodel.ProjectNodeConclusionRule{{Comparison: NodeConclusionVeto, WhenOptionIDs: []string{"fail"}, OptionID: "fail"}},
	}
	input.ConclusionID = "fail"
	ConfirmRecordNodeAttempt(&attempt, "first", false, false, input, nil, nil, nil, time.Time{})
	_, complete, blocked, err := CheckRecordNodeConfirmation(attempt, node, "second", eligible, input, false, time.Time{}, RecordNodeConclusionEvidence{})
	if err != nil || complete || blocked == nil || !blocked.Blocked {
		t.Fatalf("wanted a blocked conclusion, got %+v, %v", blocked, err)
	}
	ConfirmRecordNodeAttempt(&attempt, "second", false, false, input, blocked, nil, nil, time.Time{})
	input.ConclusionID = "pass"
	check("first", MyWorkWaitingForMe)
	check("second", MyWorkWaitingForMe)
}

func TestRecordNodeHandlingVacantRole(t *testing.T) {
	node := configmodel.ProjectWorkflowNode{Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked, RoleIDs: []string{"qa", "lead"}}
	attempt := configmodel.RecordNodeAttempt{State: NodeActive, Votes: []configmodel.RecordNodeVote{{MemberID: "first"}}}
	roles := map[string][]string{"qa": {"first"}, "lead": {"departed"}}
	eligible := RecordNodeAssigneesFromEditors(roles, node, nil, []string{"first"})
	if got := RecordNodeHandlingState(attempt, node, "first", eligible, roles, false, "", ""); got != MyWorkWaitingForOthers {
		t.Fatalf("a vacant role prompted a second vote: %q", got)
	}
}

func TestRecordNodeHandlingState(t *testing.T) {
	active := configmodel.RecordNodeAttempt{State: NodeActive, Attempt: 2}
	eligible := map[string]bool{"owner": true, "peer": true}
	node := configmodel.ProjectWorkflowNode{Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked}
	for _, test := range []struct{ state, diagnostic, want string }{
		{"pending", "", MyWorkPendingExecution},
		{"pending", "review_issues_open", MyWorkPendingExecution},
		{"pending", "intent_technical_failure", MyWorkPendingExecution},
		{"pending", "node_intent_waiting_for_countersignatures", MyWorkWaitingForOthers},
		{"revoked", "withdrawn", MyWorkWaitingForMe},
		{"revoked", "superseded", MyWorkWaitingForMe},
		{"revoked", "intent_authority_changed", MyWorkWaitingForMe},
		{"expired", "intent_expired", MyWorkWaitingForMe},
		{"blocked", "intent_technical_failure_limit", MyWorkWaitingForMe},
		{"applied", "", MyWorkWaitingForMe},
	} {
		if got := RecordNodeHandlingState(active, node, "owner", eligible, nil, false, test.state, test.diagnostic); got != test.want {
			t.Errorf("%s %q handling = %q, want %q", test.state, test.diagnostic, got, test.want)
		}
	}
	if state, code := RecordNodeSubmissionOutcome("revoked", "withdrawn"); state != "" || code != "" {
		t.Fatalf("withdrawn submission remained visible: %q %q", state, code)
	}
	if got := RecordNodeHandlingState(active, node, "owner", eligible, nil, true, "pending", ""); got != MyWorkFrozen {
		t.Fatalf("frozen node handling = %q", got)
	}
	if got := RecordNodeHandlingState(active, node, "removed", eligible, nil, true, "pending", ""); got != "" {
		t.Fatalf("former owner saw %q", got)
	}
	automatic := configmodel.ProjectWorkflowNode{Completion: AutomaticNodeCompletion, AssigneeMode: NodeAssigneeModeRoleLinked}
	if got := RecordNodeHandlingState(active, automatic, "owner", eligible, nil, false, "", ""); got != "" {
		t.Fatalf("automatic node handling = %q", got)
	}
	for _, attempt := range []configmodel.RecordNodeAttempt{
		{State: NodeCompleted},
		{State: NodeActive, InvalidatedAt: &time.Time{}},
		{State: NodeActive, ArchivedByWorkflowMigration: true},
	} {
		if got := RecordNodeHandlingState(attempt, node, "owner", eligible, nil, false, "pending", ""); got != "" {
			t.Errorf("inactive attempt %+v returned %q", attempt, got)
		}
	}
}
