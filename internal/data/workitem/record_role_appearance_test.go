package workitem

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestWorkflowMigrationPreservesRoleAppearance(t *testing.T) {
	before := workitembiz.Record{
		Values:          map[string]json.RawMessage{"flag": json.RawMessage("true")},
		RoleDefinitions: []configmodel.ProjectRoleDefinition{{ID: "existing-on"}},
		RoleAssignments: map[string][]string{"existing-on": {"reviewer"}},
	}
	before.SetInactiveRoleIDs([]string{"existing-off", "removed"})
	source := &recordFlowSnapshot{Roles: []configmodel.ProjectRoleDefinition{{ID: "existing-on"}, {ID: "existing-off"}, {ID: "removed"}}}
	target := configmodel.ProjectWorkItemType{
		RoleIDs: []string{"existing-off", "existing-on", "manual", "matching", "other-line"},
		RoleAppearancePolicies: map[string]configmodel.RoleAppearancePolicy{
			"existing-on": {Mode: roleAppearanceManual},
			"manual":      {Mode: roleAppearanceManual},
			"matching": {Mode: roleAppearanceConditional, Groups: []configmodel.RoleAppearanceGroup{{
				Conditions: []configmodel.ProjectFormCondition{{FieldID: "flag", Equals: json.RawMessage("true")}},
			}}},
			"other-line": {Mode: roleAppearanceConditional, Groups: []configmodel.RoleAppearanceGroup{{BusinessLineKey: "review"}}},
		},
	}
	inactive, err := workflowMigrationInactiveRoles(t.Context(), recordAccess{}, before, source, target)
	if err != nil || !slices.Equal(inactive, []string{"existing-off", "manual", "other-line"}) {
		t.Fatalf("unexpected migrated role appearance: %v, %v", inactive, err)
	}
	targetFlow := recordFlowSnapshot{Roles: make([]configmodel.ProjectRoleDefinition, 0, len(target.RoleIDs))}
	for _, id := range target.RoleIDs {
		targetFlow.Roles = append(targetFlow.Roles, configmodel.ProjectRoleDefinition{ID: id})
	}
	after := before
	after.SetInactiveRoleIDs(inactive)
	targetFlow.Apply(&after, "flow")
	if len(targetFlow.Roles) != len(target.RoleIDs) || len(after.RoleDefinitions) != 2 ||
		after.RoleDefinitions[0].ID != "existing-on" || after.RoleDefinitions[1].ID != "matching" {
		t.Fatalf("migrated record modified shared roles or exposed inactive roles: %+v, %+v", targetFlow.Roles, after.RoleDefinitions)
	}
	_, _, err = planRecordWorkflowMigrationRoles(before, after.RoleDefinitions,
		[]RecordWorkflowMigrationRoleMapping{{SourceRoleID: "existing-on", TargetRoleID: "manual"}})
	if err == nil {
		t.Fatal("migration accepted a role mapping into an inactive target role")
	}
}
