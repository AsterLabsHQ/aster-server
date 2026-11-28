package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestSpacePlanDraftPermissionConfiguration(t *testing.T) {
	flow := SpaceNodeFlow{PlanDraftPermissions: &SpacePlanDraftPermissions{EditRoleIDs: []string{"z", "a"}, PublishRoleIDs: []string{"b"}}}
	if err := normalizeSpacePlanDraftPermissions(&flow); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(flow.PlanDraftPermissions.EditRoleIDs, []string{"a", "z"}) {
		t.Fatalf("role order not normalized: %+v", flow.PlanDraftPermissions)
	}
	if err := validateSpacePlanDraftRoles(flow.PlanDraftPermissions, map[string]bool{"a": true, "b": true}); err == nil {
		t.Fatal("unbound edit role accepted")
	}
	if err := validateDefinedSpacePlanDraftRoles(flow.PlanDraftPermissions, map[string]SpaceRole{"a": {ID: "a"}, "z": {ID: "z"}}); err == nil {
		t.Fatal("undefined publish role accepted")
	}
	duplicate := SpaceNodeFlow{PlanDraftPermissions: &SpacePlanDraftPermissions{EditRoleIDs: []string{"a", "a"}}}
	if err := normalizeSpacePlanDraftPermissions(&duplicate); err == nil {
		t.Fatal("duplicate role accepted")
	}
	copied := rewriteSpaceImportNodeFlow(flow, func(_, id string) string { return id }, func(list []string) []string {
		return rewriteSpaceImportReferences(list, "role", func(_, id string) string { return "imported-" + id })
	})
	if !reflect.DeepEqual(copied.PlanDraftPermissions, &SpacePlanDraftPermissions{EditRoleIDs: []string{"imported-a", "imported-z"}, PublishRoleIDs: []string{"imported-b"}}) ||
		!slices.Equal(flow.PlanDraftPermissions.PublishRoleIDs, []string{"b"}) {
		t.Fatalf("workflow role references were not independently rewritten: %+v", copied.PlanDraftPermissions)
	}
	for _, tc := range []struct {
		flow SpaceNodeFlow
		want bool
	}{{}, {flow: SpaceNodeFlow{PlanDraftPermissions: &SpacePlanDraftPermissions{}}, want: true}} {
		body, err := json.Marshal(tc.flow)
		if err != nil {
			t.Fatal(err)
		}
		var decoded SpaceNodeFlow
		if err := json.Unmarshal(body, &decoded); err != nil || (decoded.PlanDraftPermissions != nil) != tc.want {
			t.Fatalf("incorrect absent/empty policy distinction: %s, %v", body, err)
		}
	}
}

func TestRecordPlanDraftPermissionsActiveMembers(t *testing.T) {
	roleIDs := &SpacePlanDraftPermissions{EditRoleIDs: []string{"editor"}, PublishRoleIDs: []string{"publisher"}}
	flow := &recordFlowSnapshot{NodeFlow: &SpaceNodeFlow{PlanDraftPermissions: roleIDs}}
	root := Record{RoleAssignments: map[string][]string{"editor": {"editor"}, "publisher": {"publisher", "inactive"}}}
	for _, tc := range []struct {
		name, member  string
		admin         bool
		app           bool
		flow          *recordFlowSnapshot
		inactiveRoles []string
		edit, publish bool
	}{
		{name: "unconfigured baseline", member: "other", edit: true, publish: true},
		{name: "admin", member: "admin", admin: true, flow: flow, edit: true, publish: true},
		{name: "editor", member: "editor", flow: flow, edit: true},
		{name: "publisher implies edit", member: "publisher", flow: flow, edit: true, publish: true},
		{name: "inactive role", member: "inactive", flow: flow, inactiveRoles: []string{"publisher"}},
		{name: "app unconfigured", app: true, edit: true, publish: true},
		{name: "app configured", app: true, flow: flow},
		{name: "empty is admin only", member: "editor", flow: &recordFlowSnapshot{NodeFlow: &SpaceNodeFlow{PlanDraftPermissions: &SpacePlanDraftPermissions{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actor := Principal{MemberID: tc.member}
			if tc.app {
				actor.AppID = "application"
				actor.InstallationID = "installation"
			}
			record := root
			record.inactiveRoleIDs = tc.inactiveRoles
			edit, publish, err := recordPlanDraftPermissions(t.Context(), recordAccess{actor: actor, admin: tc.admin}, record, tc.flow)
			if edit != tc.edit || publish != tc.publish || err != nil {
				t.Fatalf("edit=%v publish=%v err=%v", edit, publish, err)
			}
		})
	}
}
