package configengine

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestProjectPlanDraftPermissionConfiguration(t *testing.T) {
	flow := ProjectNodeFlow{PlanDraftPermissions: &ProjectPlanDraftPermissions{EditRoleIDs: []string{"z", "a"}, PublishRoleIDs: []string{"b"}}}
	if err := normalizeProjectPlanDraftPermissions(&flow); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(flow.PlanDraftPermissions.EditRoleIDs, []string{"a", "z"}) {
		t.Fatalf("role order not normalized: %+v", flow.PlanDraftPermissions)
	}
	if err := validateProjectPlanDraftRoles(flow.PlanDraftPermissions, map[string]bool{"a": true, "b": true}); err == nil {
		t.Fatal("unbound edit role accepted")
	}
	if err := validateDefinedProjectPlanDraftRoles(flow.PlanDraftPermissions, map[string]ProjectRoleDefinition{"a": {ID: "a"}, "z": {ID: "z"}}); err == nil {
		t.Fatal("undefined publish role accepted")
	}
	duplicate := ProjectNodeFlow{PlanDraftPermissions: &ProjectPlanDraftPermissions{EditRoleIDs: []string{"a", "a"}}}
	if err := normalizeProjectPlanDraftPermissions(&duplicate); err == nil {
		t.Fatal("duplicate role accepted")
	}
	copied := rewriteProjectImportNodeFlow(flow, func(_, id string) string { return id }, func(list []string) []string {
		return rewriteProjectImportReferences(list, "role", func(_, id string) string { return "imported-" + id })
	})
	if !reflect.DeepEqual(copied.PlanDraftPermissions, &ProjectPlanDraftPermissions{EditRoleIDs: []string{"imported-a", "imported-z"}, PublishRoleIDs: []string{"imported-b"}}) ||
		!slices.Equal(flow.PlanDraftPermissions.PublishRoleIDs, []string{"b"}) {
		t.Fatalf("workflow role references were not independently rewritten: %+v", copied.PlanDraftPermissions)
	}
	for _, tc := range []struct {
		flow ProjectNodeFlow
		want bool
	}{{}, {flow: ProjectNodeFlow{PlanDraftPermissions: &ProjectPlanDraftPermissions{}}, want: true}} {
		body, err := json.Marshal(tc.flow)
		if err != nil {
			t.Fatal(err)
		}
		var decoded ProjectNodeFlow
		if err := json.Unmarshal(body, &decoded); err != nil || (decoded.PlanDraftPermissions != nil) != tc.want {
			t.Fatalf("incorrect absent/empty policy distinction: %s, %v", body, err)
		}
	}
}
