package configengine

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNodeCompletionTipsValidation(t *testing.T) {
	baseFlow := func(node ProjectWorkflowNode) *ProjectNodeFlow {
		return &ProjectNodeFlow{
			StartNodeID:        node.ID,
			InProgressStatusID: "working",
			CompletedStatusID:  "done",
			Nodes:              []ProjectWorkflowNode{node},
		}
	}

	// Trimmed multi-line plain text up to 1000 runes is valid.
	longValid := strings.Repeat("提", MaxNodeCompletionTipsRunes)
	flow := baseFlow(ProjectWorkflowNode{
		ID: "review", Name: "评审", Completion: "any", RoleIDs: []string{"lead"},
		CompletionTips: "  第一行\n第二行  ",
	})
	if err := NormalizeProjectNodeFlowDraft(flow); err != nil {
		t.Fatalf("valid completionTips rejected: %v", err)
	}
	if flow.Nodes[0].CompletionTips != "第一行\n第二行" {
		t.Fatalf("completionTips not trimmed: %q", flow.Nodes[0].CompletionTips)
	}

	maxFlow := baseFlow(ProjectWorkflowNode{
		ID: "review", Name: "评审", Completion: "any", RoleIDs: []string{"lead"},
		CompletionTips: longValid,
	})
	if err := NormalizeProjectNodeFlowDraft(maxFlow); err != nil {
		t.Fatalf("1000-rune completionTips rejected: %v", err)
	}

	// Over 1000 runes is rejected.
	tooLong := baseFlow(ProjectWorkflowNode{
		ID: "review", Name: "评审", Completion: "any", RoleIDs: []string{"lead"},
		CompletionTips: longValid + "超",
	})
	if err := NormalizeProjectNodeFlowDraft(tooLong); !errs.HasCode(err, "invalid_project_workflow_node") {
		t.Fatalf("expected invalid_project_workflow_node for >1000 runes, got %v", err)
	}

	// NUL byte is rejected.
	nulFlow := baseFlow(ProjectWorkflowNode{
		ID: "review", Name: "评审", Completion: "any", RoleIDs: []string{"lead"},
		CompletionTips: "bad\x00tip",
	})
	if err := NormalizeProjectNodeFlowDraft(nulFlow); !errs.HasCode(err, "invalid_project_workflow_node") {
		t.Fatalf("expected invalid_project_workflow_node for NUL byte, got %v", err)
	}

	// Automatic nodes cannot carry completionTips.
	autoNode := ProjectWorkflowNode{
		ID: "auto", Name: "自动", Completion: AutomaticNodeCompletion, AssigneeMode: NodeAssigneeModeRoleLinked, DefaultScheduleMode: NodeScheduleModeNodeTotal,
		CompletionTips: "不应出现在自动节点",
	}
	if ValidProjectAutomaticNode(autoNode) {
		t.Fatal("automatic node with completionTips must be rejected")
	}
}
