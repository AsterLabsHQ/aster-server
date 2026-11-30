package store

import (
	"errors"
	"testing"
)

func TestWorkflowMigrationPreservesRequiredApprovals(t *testing.T) {
	for _, node := range []ProjectWorkflowNode{
		{ID: "unanimous", Name: "会签", Completion: "all"},
		{ID: "restricted", Name: "指定负责人审批", Completion: "any", Restricted: true},
	} {
		t.Run(node.ID, func(t *testing.T) {
			err := validateRecordWorkflowMigrationCompletion(recordFlowSnapshot{}, node, nil)
			var issue *Error
			if !errors.As(err, &issue) || issue.Code != "workflow_migration_node_approval_required" {
				t.Fatalf("presets cannot substitute for configured approval: %v", err)
			}
		})
	}

	source := ProjectWorkflowNode{ID: "review", Completion: "any"}
	target := source
	target.Restricted = true
	if compatibleRecordWorkflowMigrationApproval(recordFlowSnapshot{}, recordFlowSnapshot{}, source, target, RecordNodeAttempt{}) {
		t.Fatal("a newly restricted node must obtain approval in the target workflow")
	}
}
