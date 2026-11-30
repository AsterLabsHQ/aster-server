package store

import "testing"

func TestNodeNonClosingConfirmationRequiresPossibleChange(t *testing.T) {
	node := ProjectWorkflowNode{Completion: "any", Conclusion: &ProjectNodeConclusion{
		Comment: NodeConclusionCommentNone,
		Options: []ProjectNodeConclusionOption{
			{ID: "passed", Name: "通过", Outcome: NodeConclusionPassed},
			{ID: "failed", Name: "不通过", Outcome: NodeConclusionFailed},
		},
		RequirePass: true,
	}}
	eligible := map[string]bool{"owner": true}
	attempt := RecordNodeAttempt{State: nodeActive}
	if !recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "owner", false, false) {
		t.Fatal("initial failing opinion should still be recordable")
	}
	attempt.Votes = []RecordNodeVote{{MemberID: "owner", ConclusionID: "failed"}}
	attempt.Conclusion = &RecordNodeConclusion{OptionID: "failed", Outcome: NodeConclusionFailed, Blocked: true}
	if recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "owner", true, false) {
		t.Fatal("repeating the only failing opinion cannot change this review")
	}
	node.Conclusion.Comment = NodeConclusionCommentOptional
	if !recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "owner", true, false) {
		t.Fatal("editing an allowed opinion comment can change this review")
	}
}
