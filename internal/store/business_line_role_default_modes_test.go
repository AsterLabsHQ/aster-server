package store

import (
	"fmt"
	"slices"
	"testing"
)

func TestBusinessLineRoleDefaultModeValidation(t *testing.T) {
	for _, tc := range []struct {
		name, role, mode string
		wantError        bool
	}{
		{name: "unrecognized mode", role: "qa", mode: "unknown", wantError: true},
		{name: "unbound role", role: "other-role", mode: "nearest", wantError: true},
		{name: "union requires a multiple-person role", role: "qa", mode: "union", wantError: true},
		{name: "nearest is allowed on a dormant single-person role", role: "qa", mode: "nearest"},
		{name: "union is allowed on a dormant multiple-person role", role: "author", mode: "union"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := projectFormTestConfiguration()
			for i := range config.Roles {
				if config.Roles[i].ID == "author" {
					config.Roles[i].Multiple = true
				}
			}
			config.Types[0].RoleDefaultBusinessLineModes = map[string]string{tc.role: tc.mode}
			err := normalizeProjectDefinition(&config)
			if err == nil {
				err = validateProjectPublication(config)
			}
			if tc.wantError {
				requireWorkflowSelectionValidationCode(t, err, "invalid_role_default_business_line_mode")
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBusinessLineRoleDefaultUnionCardinality(t *testing.T) {
	kind := ProjectWorkItemType{
		RoleDefaultBusinessLineModes: map[string]string{"team": "union"},
		RoleDefaultRules: []RoleDefaultRule{
			{ID: "root", RoleID: "team", BusinessLineKey: "root", BindingKey: "root-team"},
			{ID: "child", RoleID: "team", BusinessLineKey: "child", BindingKey: "child-team"},
			{ID: "child-extra", RoleID: "team", BusinessLineKey: "child", BindingKey: "child-extra-team"},
		},
	}
	members := make([]string, 50)
	for i := range members {
		members[i] = fmt.Sprintf("member-%02d", i)
	}
	bindings := map[string][]string{"root-team": members, "child-team": {"member-00", "member-01"}}
	access := recordAccess{roleDefaults: &recordRoleDefaultsSnapshot{bindings: bindings}}
	record := Record{RoleDefinitions: []ProjectRoleDefinition{{ID: "team", Multiple: true}}}
	if err := access.applyRecordRoleDefaults(t.Context(), kind, nil, &record, "child", "root"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(record.RoleAssignments["team"], members) {
		t.Fatalf("the limit should be applied after deduplication: %+v", record.RoleAssignments)
	}
	bindings["child-extra-team"] = []string{"member-00", "member-50"}
	record.RoleAssignments = nil
	requireWorkflowSelectionValidationCode(t,
		access.applyRecordRoleDefaults(t.Context(), kind, nil, &record, "child", "root"),
		"role_default_union_too_large")
	if len(record.RoleAssignments) != 0 {
		t.Fatalf("an invalid union should never write a partial team: %+v", record.RoleAssignments)
	}
	explicit := map[string][]string{"team": {}}
	if err := access.applyRecordRoleDefaults(t.Context(), kind, explicit, &record, "child", "root"); err != nil {
		t.Fatal(err)
	}
	if len(record.RoleAssignments["team"]) != 0 {
		t.Fatalf("explicit empty should suppress an oversized automatic assignment: %+v", record.RoleAssignments)
	}
}
