package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestNodeAssigneeDefaultsValidation(t *testing.T) {
	for _, tc := range []struct {
		name, nodeMode, completion, resourceID, want string
		roles                                        []string
		defaults                                     NodeAssigneeDefaults
	}{
		{name: "uniform direct", nodeMode: NodeAssigneeModeDirect, defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{BindingKey: "intake-team"},
		}},
		{name: "conditional scope", nodeMode: NodeAssigneeModeRoleScope, roles: []string{"reviewer", "qa"}, defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsUnion, Rules: []NodeAssigneeDefaultRule{{ID: "team", BusinessLineKey: "ios", RoleIDs: []string{"reviewer"}}},
			Fallback: &NodeAssigneeDefaultSource{RoleIDs: []string{"qa"}},
		}},
		{name: "reject missing mode", nodeMode: NodeAssigneeModeDirect, want: "invalid_node_assignee_defaults", defaults: NodeAssigneeDefaults{
			Fallback: &NodeAssigneeDefaultSource{BindingKey: "intake-team"},
		}},
		{name: "reject unconditional group", nodeMode: NodeAssigneeModeDirect, want: "invalid_node_assignee_default_rule", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Rules: []NodeAssigneeDefaultRule{{ID: "team", BindingKey: "intake-team"}},
		}},
		{name: "reject duplicate group ID", nodeMode: NodeAssigneeModeDirect, want: "invalid_node_assignee_default_rule", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsUnion, Rules: []NodeAssigneeDefaultRule{{ID: "team", BusinessLineKey: "ios", BindingKey: "mobile"},
				{ID: "team", BusinessLineKey: "web", BindingKey: "desktop"}},
		}},
		{name: "reject direct role source", nodeMode: NodeAssigneeModeDirect, want: "invalid_node_assignee_default_source", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{RoleIDs: []string{"qa"}},
		}},
		{name: "reject out of scope role source", nodeMode: NodeAssigneeModeRoleScope, roles: []string{"reviewer"}, want: "invalid_node_assignee_default_source", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{RoleIDs: []string{"qa"}},
		}},
		{name: "reject scoped binding source", nodeMode: NodeAssigneeModeRoleScope, roles: []string{"reviewer"}, want: "invalid_node_assignee_default_source", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{BindingKey: "intake-team"},
		}},
		{name: "reject linked", roles: []string{"reviewer"}, want: "invalid_node_assignee_defaults", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{BindingKey: "intake-team"},
		}},
		{name: "reject resource", roles: []string{"reviewer"}, resourceID: "review", want: "invalid_node_assignee_defaults", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{BindingKey: "intake-team"},
		}},
		{name: "reject automatic", completion: automaticNodeCompletion, want: "invalid_space_automatic_node", defaults: NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Fallback: &NodeAssigneeDefaultSource{BindingKey: "intake-team"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{ID: "intake", Name: "Intake", Completion: tc.completion,
				AssigneeMode: tc.nodeMode, ResourceID: tc.resourceID, RoleIDs: tc.roles, AssigneeDefaults: &tc.defaults}}}
			assertNodeAssigneeModeError(t, normalizeSpaceNodeFlowDraft(&flow), tc.want)
			if tc.want == "" && flow.Nodes[0].AssigneeDefaults.Rules == nil {
				t.Fatal("normalized uniform defaults must serialize rules as an empty array")
			}
		})
	}
}

func TestNodeAssigneeDefaultConditionChecksEveryBoundType(t *testing.T) {
	config := SpaceConfiguration{Revision: 1,
		Fields: []SpaceField{{ID: "mobile", Key: "mobile", Name: "Mobile", Kind: "boolean"}},
		Types: []SpaceType{
			{ID: "task", Key: "task", Name: "Task", WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery", FieldBindings: []SpaceFieldBinding{{FieldID: "mobile"}}},
			{ID: "issue", Key: "issue", Name: "Issue", WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery", FieldBindings: []SpaceFieldBinding{{FieldID: "mobile"}}},
		},
		Workflows: []SpaceWorkflow{{ID: "delivery", Key: "delivery", Name: "Delivery", InitialStatusID: "todo",
			Statuses: []WorkflowStatus{{ID: "todo", Name: "To do", Category: "todo"}, {ID: "doing", Name: "Doing", Category: "in_progress"}, {ID: "done", Name: "Done", Category: "done"}},
			NodeFlow: &SpaceNodeFlow{StartNodeID: "intake", InProgressStatusID: "doing", CompletedStatusID: "done", Nodes: []SpaceWorkflowNode{{
				ID: "intake", Name: "Intake", AssigneeMode: NodeAssigneeModeDirect, AssigneeDefaults: &NodeAssigneeDefaults{
					Mode: NodeAssigneeDefaultsFirstMatch, Rules: []NodeAssigneeDefaultRule{{ID: "mobile-rule", BindingKey: "mobile-team",
						Conditions: []SpaceFormCondition{{FieldID: "mobile", Equals: json.RawMessage(`true`)}}}},
				},
			}}},
		}},
	}
	assertNodeAssigneeModeError(t, normalizeSpaceConfiguration(&config), "")
	assertNodeAssigneeModeError(t, validateSpacePublication(config), "")
	config.Types[1].FieldBindings[0].ReadGroupIDs = []string{"private"}
	assertNodeAssigneeModeError(t, validateSpacePublication(config), "invalid_node_assignee_default_condition")
	config.Types[1].FieldBindings = nil
	assertNodeAssigneeModeError(t, validateSpacePublication(config), "invalid_node_assignee_default_condition")
	config.Types = nil
	config.Fields = nil
	assertNodeAssigneeModeError(t, validateSpacePublication(config), "invalid_node_assignee_default_condition")
}

func TestNodeAssigneeDefaultsImportAndProjectBindings(t *testing.T) {
	workflow := SpaceWorkflow{ID: "delivery", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{
		{ID: "start", AssigneeMode: NodeAssigneeModeDirect, AssigneeDefaults: &NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsFirstMatch, Rules: []NodeAssigneeDefaultRule{{ID: "match", BusinessLineKey: "mobile", BindingKey: "team",
				Conditions: []SpaceFormCondition{{FieldID: "audience", Equals: json.RawMessage(`"ios"`)}}}},
			Fallback: &NodeAssigneeDefaultSource{BindingKey: "shared"},
		}},
		{ID: "review", AssigneeMode: NodeAssigneeModeRoleScope, RoleIDs: []string{"reviewer"}, AssigneeDefaults: &NodeAssigneeDefaults{
			Mode: NodeAssigneeDefaultsUnion, Rules: []NodeAssigneeDefaultRule{{ID: "match", BusinessLineKey: "web", RoleIDs: []string{"reviewer"}}},
			Fallback: &NodeAssigneeDefaultSource{RoleIDs: []string{"reviewer"}},
		}},
	}}}
	component := spaceImportComponent{Ref: SpaceDefinitionRef{Kind: spaceDefinitionWorkflow, ID: "delivery"}, Definition: workflow}
	field := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "audience"}
	role := SpaceDefinitionRef{Kind: spaceDefinitionRole, ID: "reviewer"}
	if dependencies := rewriteSpaceImportComponent(component, nil, "delivery", "Delivery").Dependencies; !slices.Contains(dependencies, field) || !slices.Contains(dependencies, role) {
		t.Fatalf("node default dependencies lost during import: %v", dependencies)
	}
	imported := rewriteSpaceImportComponent(component, map[SpaceDefinitionRef]string{field: "new-field", role: "new-role"}, "delivery", "Delivery").Definition.(SpaceWorkflow)
	first, second := imported.NodeFlow.Nodes[0].AssigneeDefaults, imported.NodeFlow.Nodes[1].AssigneeDefaults
	if first.Rules[0].Conditions[0].FieldID != "new-field" || first.Rules[0].BusinessLineKey != "mobile" || first.Rules[0].BindingKey != "team" ||
		first.Fallback.BindingKey != "shared" || !slices.Equal(second.Fallback.RoleIDs, []string{"new-role"}) ||
		!slices.Equal(second.Rules[0].RoleIDs, []string{"new-role"}) || workflow.NodeFlow.Nodes[0].AssigneeDefaults.Rules[0].Conditions[0].FieldID != field.ID {
		t.Fatalf("rewritten defaults = %+v, %+v", first, second)
	}
	release := SpaceRelease{Configuration: SpaceConfiguration{Workflows: []SpaceWorkflow{workflow}, Roles: []SpaceRole{{ID: "reviewer"}},
		Types: []SpaceType{{RoleDefaultRules: []RoleDefaultRule{{RoleID: "reviewer", BindingKey: "shared"}}}}}}
	if got := projectRoleDefaultKeyLimits(&release); !reflect.DeepEqual(got, map[string]int{"team": 50, "shared": 1}) {
		t.Fatalf("project binding limits = %v", got)
	}
}
