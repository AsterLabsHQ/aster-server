package workitem

import (
	"errors"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestWorkflowMigrationPreservesRequiredApprovals(t *testing.T) {
	for _, node := range []configmodel.ProjectWorkflowNode{
		{ID: "unanimous", Name: "会签", Completion: "all", AssigneeMode: nodeAssigneeModeRoleLinked},
		{ID: "restricted", Name: "指定负责人审批", Completion: "any", AssigneeMode: nodeAssigneeModeRoleLinked, Restricted: true},
	} {
		t.Run(node.ID, func(t *testing.T) {
			err := validateRecordWorkflowMigrationCompletion(recordFlowSnapshot{}, node, nil)
			var issue *errs.Error
			if !errors.As(err, &issue) || issue.Code != "workflow_migration_node_approval_required" {
				t.Fatalf("presets cannot substitute for configured approval: %v", err)
			}
		})
	}

	source := configmodel.ProjectWorkflowNode{ID: "review", Completion: "any", AssigneeMode: nodeAssigneeModeRoleLinked}
	target := source
	target.Restricted = true
	if compatibleRecordWorkflowMigrationApproval(recordFlowSnapshot{}, recordFlowSnapshot{}, source, target, configmodel.RecordNodeAttempt{}) {
		t.Fatal("a newly restricted node must obtain approval in the target workflow")
	}
}

func TestWorkflowMigrationRestartsReviewedIndependentNodeAssignees(t *testing.T) {
	linked := configmodel.ProjectWorkflowNode{ID: "review", Completion: "all", AssigneeMode: nodeAssigneeModeRoleLinked, RoleIDs: []string{"reviewer"}}
	snapshot := recordFlowSnapshot{Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Multiple: true}}}
	for _, mode := range []string{workitemmodel.NodeAssigneeModeRoleLinked, workitemmodel.NodeAssigneeModeDirect, workitemmodel.NodeAssigneeModeRoleScope} {
		t.Run(mode, func(t *testing.T) {
			target := linked
			target.AssigneeMode = mode
			if mode == workitemmodel.NodeAssigneeModeDirect {
				target.RoleIDs = nil
			}
			expected := mode == workitemmodel.NodeAssigneeModeRoleLinked
			if got := compatibleRecordWorkflowMigrationApproval(snapshot, snapshot, linked, target, configmodel.RecordNodeAttempt{}); got != expected {
				t.Fatalf("linked to %s carried old approval = %v, want %v", mode, got, expected)
			}
			if got := compatibleRecordWorkflowMigrationApproval(snapshot, snapshot, target, target, configmodel.RecordNodeAttempt{}); got != expected {
				t.Fatalf("%s to same mode carried old approval = %v, want %v", mode, got, expected)
			}
		})
	}
}

func TestWorkflowMigrationKeepsConclusionsConsistent(t *testing.T) {
	percent := 50
	conclusion := &configmodel.ProjectNodeConclusion{
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "go", Name: "Go", Outcome: configmodel.NodeConclusionPassed},
			{ID: "risk", Name: "Go with risk", Outcome: configmodel.NodeConclusionPassed},
			{ID: "nogo", Name: "Not go", Outcome: configmodel.NodeConclusionFailed},
		},
		Overall:          nodeConclusionOverallRule,
		Rules:            []configmodel.ProjectNodeConclusionRule{{OptionID: "nogo", WhenOptionIDs: []string{"nogo"}, Comparison: workitemmodel.NodeConclusionMoreThan, Percent: &percent}},
		FallbackOptionID: "go",
		RequirePass:      true,
	}
	review := configmodel.ProjectWorkflowNode{ID: "review", Name: "评审", Completion: "any", AssigneeMode: nodeAssigneeModeRoleLinked, Conclusion: conclusion}
	changed := review
	cloned := *conclusion
	cloned.Options = slices.Clone(conclusion.Options[:2])
	changed.Conclusion = &cloned
	if compatibleRecordWorkflowMigrationApproval(recordFlowSnapshot{}, recordFlowSnapshot{}, review, changed, configmodel.RecordNodeAttempt{}) {
		t.Fatal("carried an approval across different conclusion options")
	}
	err := validateRecordWorkflowMigrationCompletion(recordFlowSnapshot{}, review, nil)
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != "workflow_migration_node_conclusion_required" {
		t.Fatalf("migration completed a conclusion node: %v", err)
	}
}
