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
	if !recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "owner", false, false, recordNodeConclusionEvidence{}) {
		t.Fatal("initial failing opinion should still be recordable")
	}
	attempt.Votes = []RecordNodeVote{{MemberID: "owner", ConclusionID: "failed"}}
	attempt.Conclusion = &RecordNodeConclusion{OptionID: "failed", Outcome: NodeConclusionFailed, Blocked: true}
	if recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "owner", true, false, recordNodeConclusionEvidence{}) {
		t.Fatal("repeating the only failing opinion cannot change this review")
	}
	node.Conclusion.Comment = NodeConclusionCommentOptional
	if !recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "owner", true, false, recordNodeConclusionEvidence{}) {
		t.Fatal("editing an allowed opinion comment can change this review")
	}
}

func TestNodeNonClosingConfirmationUsesElementEvidence(t *testing.T) {
	node := ProjectWorkflowNode{Completion: "all", Conclusion: &ProjectNodeConclusion{
		Comment: NodeConclusionCommentNone, Overall: NodeConclusionOverallRule, RequirePass: true,
		Options: []ProjectNodeConclusionOption{
			{ID: "approved", Name: "Approved", Outcome: NodeConclusionPassed},
			{ID: "rejected", Name: "Rejected", Outcome: NodeConclusionFailed},
		},
		Rules: []ProjectNodeConclusionRule{{Source: NodeConclusionRuleSourceElements, RequiredElementsOnly: true,
			Comparison: NodeConclusionVeto, WhenOptionIDs: []string{NodeConclusionFailed}, OptionID: "rejected"}},
		FallbackOptionID: "approved",
	}}
	eligible := map[string]bool{"reviewer": true}
	attempt := RecordNodeAttempt{State: nodeActive}
	var evidence recordNodeConclusionEvidence
	evidence.addElementOutcome(NodeConclusionFailed, false)
	if recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "reviewer", false, false, evidence) {
		t.Fatal("an optional failing element cannot change a required-only rule")
	}
	evidence.addElementOutcome(NodeConclusionFailed, true)
	if !recordNodeCanConfirmWithoutClosing(node, attempt, eligible, "reviewer", false, false, evidence) {
		t.Fatal("a required failing element allows submitting a blocked review opinion")
	}
}
