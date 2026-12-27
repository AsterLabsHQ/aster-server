package configengine

import (
	"errors"
	"testing"
)

func TestProjectNodeAssigneeModes(t *testing.T) {
	for _, scenario := range []struct {
		name, mode, completion, resource, draftError, publishError string
		roles                                                      []string
	}{
		{name: "default linked", roles: []string{"owner"}},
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
			want := scenario.mode
			if want == "" {
				want = NodeAssigneeModeRoleLinked
			}
			if got := flow.Nodes[0].AssigneeMode; got != want {
				t.Fatalf("assigneeMode = %s, want %s", got, want)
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
