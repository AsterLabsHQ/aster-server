package model

import (
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNodeConfirmationRequiresChangedOpinionAfterFailure(t *testing.T) {
	node := configmodel.ProjectWorkflowNode{Completion: "any", AssigneeMode: NodeAssigneeModeRoleLinked, Conclusion: &configmodel.ProjectNodeConclusion{
		Comment: NodeConclusionCommentNone,
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "passed", Name: "通过", Outcome: NodeConclusionPassed},
			{ID: "failed", Name: "不通过", Outcome: NodeConclusionFailed},
		},
		RequirePass: true,
	}}
	eligible := map[string]bool{"owner": true}
	attempt := configmodel.RecordNodeAttempt{State: NodeActive}
	input := RecordNodeActionInput{Action: "confirm", ConclusionID: "failed"}
	_, complete, conclusion, err := CheckRecordNodeConfirmation(attempt, node, "owner", eligible, input, false, time.Time{}, RecordNodeConclusionEvidence{})
	if err != nil || complete || conclusion == nil || !conclusion.Blocked {
		t.Fatalf("initial failing opinion should be retained without completion: complete=%v conclusion=%+v error=%v", complete, conclusion, err)
	}
	attempt.Votes = []configmodel.RecordNodeVote{{MemberID: "owner", ConclusionID: "failed"}}
	attempt.Conclusion = conclusion
	_, _, _, err = CheckRecordNodeConfirmation(attempt, node, "owner", eligible, input, false, time.Time{}, RecordNodeConclusionEvidence{})
	if problem, ok := errs.As(err); !ok || problem.Code != "node_conclusion_unchanged" {
		t.Fatalf("repeating the same failing opinion must not write again: %v", err)
	}
	node.Conclusion.Comment = NodeConclusionCommentOptional
	input.Comment = "Please revise the evidence"
	_, complete, conclusion, err = CheckRecordNodeConfirmation(attempt, node, "owner", eligible, input, false, time.Time{}, RecordNodeConclusionEvidence{})
	if err != nil || complete || conclusion == nil || !conclusion.Blocked {
		t.Fatalf("changing an allowed comment should retain the revised opinion without completion: complete=%v conclusion=%+v error=%v", complete, conclusion, err)
	}
}

func TestNodeConfirmationAppliesRequiredElementEvidence(t *testing.T) {
	node := configmodel.ProjectWorkflowNode{Completion: "all", AssigneeMode: NodeAssigneeModeRoleLinked, Conclusion: &configmodel.ProjectNodeConclusion{
		Comment: NodeConclusionCommentNone, Overall: NodeConclusionOverallRule, RequirePass: true,
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "approved", Name: "Approved", Outcome: NodeConclusionPassed},
			{ID: "rejected", Name: "Rejected", Outcome: NodeConclusionFailed},
		},
		Rules: []configmodel.ProjectNodeConclusionRule{{Source: NodeConclusionRuleSourceElements, RequiredElementsOnly: true,
			Comparison: NodeConclusionVeto, WhenOptionIDs: []string{NodeConclusionFailed}, OptionID: "rejected"}},
		FallbackOptionID: "approved",
	}}
	eligible := map[string]bool{"reviewer": true}
	attempt := configmodel.RecordNodeAttempt{State: NodeActive}
	var evidence RecordNodeConclusionEvidence
	evidence.AddElementOutcome(NodeConclusionFailed, false)
	input := RecordNodeActionInput{Action: "confirm", ConclusionID: "approved"}
	_, complete, conclusion, err := CheckRecordNodeConfirmation(attempt, node, "reviewer", eligible, input, false, time.Time{}, evidence)
	if err != nil || !complete || conclusion == nil || conclusion.OptionID != "approved" {
		t.Fatalf("an optional failing element cannot change a required-only rule: complete=%v conclusion=%+v error=%v", complete, conclusion, err)
	}
	evidence.AddElementOutcome(NodeConclusionFailed, true)
	_, complete, conclusion, err = CheckRecordNodeConfirmation(attempt, node, "reviewer", eligible, input, false, time.Time{}, evidence)
	if err != nil || complete || conclusion == nil || conclusion.OptionID != "rejected" || !conclusion.Blocked {
		t.Fatalf("a required failing element should block the overall decision: complete=%v conclusion=%+v error=%v", complete, conclusion, err)
	}
}
