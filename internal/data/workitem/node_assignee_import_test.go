package workitem_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func TestNodeAssigneeDefaultsImportAndProjectBindings(t *testing.T) {
	workflow := configengine.ProjectWorkflow{ID: "delivery", NodeFlow: &configengine.ProjectNodeFlow{Nodes: []configengine.ProjectWorkflowNode{
		{ID: "start", AssigneeMode: configengine.NodeAssigneeModeDirect, AssigneeDefaults: &configengine.NodeAssigneeDefaults{
			Mode: configengine.NodeAssigneeDefaultsFirstMatch, Rules: []configengine.NodeAssigneeDefaultRule{{ID: "match", BusinessLineKey: "mobile", BindingKey: "team",
				Conditions: []configengine.ProjectFormCondition{{FieldID: "audience", Equals: json.RawMessage(`"ios"`)}}}},
			Fallback: &configengine.NodeAssigneeDefaultSource{BindingKey: "shared"},
		}},
		{ID: "review", AssigneeMode: configengine.NodeAssigneeModeRoleScope, RoleIDs: []string{"reviewer"}, AssigneeDefaults: &configengine.NodeAssigneeDefaults{
			Mode: configengine.NodeAssigneeDefaultsUnion, Rules: []configengine.NodeAssigneeDefaultRule{{ID: "match", BusinessLineKey: "web", RoleIDs: []string{"reviewer"}}},
			Fallback: &configengine.NodeAssigneeDefaultSource{RoleIDs: []string{"reviewer"}},
		}},
	}}}
	component := configengine.ImportComponent{Ref: configengine.ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionWorkflow, ID: "delivery"}, Definition: workflow}
	field := configengine.ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionField, ID: "audience"}
	role := configengine.ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionRole, ID: "reviewer"}
	if dependencies := configengine.RewriteProjectImportComponent(component, nil, "delivery", "Delivery").Dependencies; !slices.Contains(dependencies, field) || !slices.Contains(dependencies, role) {
		t.Fatalf("node default dependencies lost during import: %v", dependencies)
	}
	imported := configengine.RewriteProjectImportComponent(component, map[configengine.ProjectTemplateImportReference]string{field: "new-field", role: "new-role"}, "delivery", "Delivery").Definition.(configengine.ProjectWorkflow)
	first, second := imported.NodeFlow.Nodes[0].AssigneeDefaults, imported.NodeFlow.Nodes[1].AssigneeDefaults
	if first.Rules[0].Conditions[0].FieldID != "new-field" || first.Rules[0].BusinessLineKey != "mobile" || first.Rules[0].BindingKey != "team" ||
		first.Fallback.BindingKey != "shared" || !slices.Equal(second.Fallback.RoleIDs, []string{"new-role"}) ||
		!slices.Equal(second.Rules[0].RoleIDs, []string{"new-role"}) || workflow.NodeFlow.Nodes[0].AssigneeDefaults.Rules[0].Conditions[0].FieldID != field.ID {
		t.Fatalf("rewritten defaults = %+v, %+v", first, second)
	}
	release := configengine.ProjectDefinition{Workflows: []configengine.ProjectWorkflow{workflow}, Roles: []configengine.ProjectRoleDefinition{{ID: "reviewer"}},
		Types: []configengine.ProjectWorkItemType{{RoleDefaultRules: []configengine.RoleDefaultRule{{RoleID: "reviewer", BindingKey: "shared"}}}}}
	if got := workitem.ProjectRoleDefaultKeyLimits(&release); !reflect.DeepEqual(got, map[string]int{"team": 50, "shared": 1}) {
		t.Fatalf("project binding limits = %v", got)
	}
}
