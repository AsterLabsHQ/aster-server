package configengine

import (
	"errors"
	"slices"
	"testing"
)

func TestProjectNodeTrimRolesAreValidatedAndRemapped(t *testing.T) {
	flow := &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{
		ID: "review", Name: "Review", RoleIDs: []string{"reviewer"}, TrimRoleIDs: []string{"owner", "owner"},
	}}}
	var problem *Error
	if err := normalizeProjectNodeFlowDraft(flow); !errors.As(err, &problem) || problem.Code != "invalid_project_node_trim_role" {
		t.Fatalf("invalid duplicate trim roles were accepted: %v", err)
	}
	flow.Nodes[0].TrimRoleIDs = []string{"owner"}
	if err := normalizeProjectNodeFlowDraft(flow); err != nil {
		t.Fatal(err)
	}
	node := flow.Nodes[0]
	roles := map[string]ProjectRoleDefinition{"reviewer": {ID: "reviewer"}}
	if err := validateProjectNodeReferences(node, roles, nil); !errors.As(err, &problem) || problem.Code != "invalid_project_node_trim_role" {
		t.Fatalf("undefined trim role was accepted: %v", err)
	}
	roles["owner"] = ProjectRoleDefinition{ID: "owner"}
	if err := validateProjectNodeReferences(node, roles, nil); err != nil {
		t.Fatal(err)
	}
	bound := map[string]bool{"reviewer": true}
	if err := validateProjectNodeBinding(node, "request", bound, nil); !errors.As(err, &problem) || problem.Code != "invalid_project_node_trim_role" {
		t.Fatalf("defined but unbound trim role was accepted: %v", err)
	}
	bound["owner"] = true
	if err := validateProjectNodeBinding(node, "request", bound, nil); err != nil {
		t.Fatal(err)
	}

	config := ProjectDefinition{Workflows: []ProjectWorkflow{{ID: "flow", NodeFlow: flow}}}
	component := projectImportComponents(config)[0]
	owner := ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "owner"}
	if !slices.Contains(component.Dependencies, owner) {
		t.Fatalf("trim role is missing from workflow dependencies: %+v", component.Dependencies)
	}
	rewritten := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{owner: "mapped-owner"}, "flow", "Flow")
	rolesInFlow := rewritten.Definition.(ProjectWorkflow).NodeFlow.Nodes[0].TrimRoleIDs
	if !slices.Equal(rolesInFlow, []string{"mapped-owner"}) || !slices.Equal(flow.Nodes[0].TrimRoleIDs, []string{"owner"}) {
		t.Fatalf("trim role mapping was lost or mutated source: %+v", rolesInFlow)
	}
}
