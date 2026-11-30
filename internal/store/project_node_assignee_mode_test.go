package store

import (
	"errors"
	"testing"
)

func TestProjectNodeAssigneeModes(t *testing.T) {
	for _, scenario := range []struct {
		name, mode, completion, resource, draftError, publishError string
		roles                                                      []string
	}{
		{name: "legacy linked", roles: []string{"owner"}},
		{name: "explicit linked", mode: NodeAssigneeModeRoleLinked, roles: []string{"owner"}},
		{name: "project member selection", mode: NodeAssigneeModeDirect},
		{name: "role range selection", mode: NodeAssigneeModeRoleScope, roles: []string{"owner"}},
		{name: "role range required at publication", mode: NodeAssigneeModeRoleScope, publishError: "invalid_project_node_role"},
		{name: "direct mode with roles", mode: NodeAssigneeModeDirect, roles: []string{"owner"}, draftError: "invalid_project_node_assignee_mode"},
		{name: "resource with manual mode", mode: NodeAssigneeModeRoleScope, resource: "checklist", roles: []string{"owner"}, draftError: "invalid_project_node_assignee_mode"},
		{name: "automatic with manual mode", mode: NodeAssigneeModeDirect, completion: automaticNodeCompletion, draftError: "invalid_project_automatic_node"},
		{name: "unknown mode", mode: "everyone", draftError: "invalid_project_node_assignee_mode"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			flow := &ProjectNodeFlow{StartNodeID: "check", InProgressStatusID: "doing", CompletedStatusID: "done", Nodes: []ProjectWorkflowNode{{
				ID: "check", Name: "Check", Completion: scenario.completion, AssigneeMode: scenario.mode,
				RoleIDs: scenario.roles, ResourceID: scenario.resource,
			}}}
			assertNodeAssigneeModeError(t, normalizeProjectNodeFlowDraft(flow), scenario.draftError)
			if scenario.draftError != "" {
				return
			}
			if scenario.mode == NodeAssigneeModeRoleLinked && flow.Nodes[0].AssigneeMode != "" {
				t.Fatal("explicit role-linked configuration did not normalize to the legacy encoding")
			}
			location, err := validateProjectNodeFlowGraph(ProjectWorkflow{InitialStatusID: "todo", NodeFlow: flow,
				Statuses: []WorkflowStatus{{ID: "todo", Category: "todo"}, {ID: "doing", Category: "in_progress"}, {ID: "done", Category: "done"}},
			}, TemplatePublicationLocation{})
			assertNodeAssigneeModeError(t, err, scenario.publishError)
			if err != nil && location.ItemID != "check" {
				t.Fatalf("publication error did not identify the node: %+v", location)
			}
		})
	}
}

func assertNodeAssigneeModeError(t *testing.T, err error, expected string) {
	t.Helper()
	if expected == "" {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	var issue *Error
	if !errors.As(err, &issue) || issue.Code != expected {
		t.Fatalf("got %v, want %s", err, expected)
	}
}

func TestWorkflowMigrationRestartsReviewedIndependentNodeAssignees(t *testing.T) {
	linked := ProjectWorkflowNode{ID: "review", Completion: "all", RoleIDs: []string{"reviewer"}}
	snapshot := recordFlowSnapshot{Roles: []ProjectRoleDefinition{{ID: "reviewer", Multiple: true}}}
	for _, mode := range []string{NodeAssigneeModeRoleLinked, NodeAssigneeModeDirect, NodeAssigneeModeRoleScope} {
		t.Run(mode, func(t *testing.T) {
			target := linked
			target.AssigneeMode = mode
			if mode == NodeAssigneeModeDirect {
				target.RoleIDs = nil
			}
			expected := mode == NodeAssigneeModeRoleLinked
			if got := compatibleRecordWorkflowMigrationApproval(snapshot, snapshot, linked, target, RecordNodeAttempt{}); got != expected {
				t.Fatalf("linked to %s carried old approval = %v, want %v", mode, got, expected)
			}
			if got := compatibleRecordWorkflowMigrationApproval(snapshot, snapshot, target, target, RecordNodeAttempt{}); got != expected {
				t.Fatalf("%s to same mode carried old approval = %v, want %v", mode, got, expected)
			}
		})
	}
}
