package definition

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestPermissionGroupUsageReferenceExtraction(t *testing.T) {
	const groupID = "used-group"
	raw := []byte(`{
		"definition": {
			"types": [{
				"id": "delivery",
				"name": "交付项",
				"readGroupIds": ["used-group"],
				"visibilityRules": [{"id": "view-delivery", "name": "查看交付项", "groupIds": ["used-group"]}],
				"fieldBindings": [
					{"fieldId": "cost", "readGroupIds": ["used-group"], "writeGroupIds": ["used-group"]},
					{"fieldId": "unrelated", "readGroupIds": ["other-group"]}
				],
				"actionPolicy": {
					"create": {"groupIds": ["used-group"]},
					"update": {"groupIds": ["used-group"]},
					"batchUpdate": {"groupIds": ["used-group"]},
					"export": {"groupIds": ["used-group"]},
					"transition": {"groupIds": ["used-group"]},
					"archive": {"groupIds": ["used-group"]},
					"restore": {"groupIds": ["used-group"]},
					"delete": {"groupIds": ["used-group"]},
					"recover": {"groupIds": ["used-group"]},
					"teamWorkload": {"groupIds": ["used-group"]}
				}
			}],
			"fields": [{"id": "cost", "name": "成本"}, {"id": "unrelated", "name": "其他字段"}]
		},
		"modules": [{"id": "work", "typeId": "delivery", "name": "工作台", "visibleGroupIds": ["used-group"]}]
	}`)
	var snapshot permissionGroupUsageSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	fromDefinition := collectPermissionGroupUsage(snapshot, groupID)
	snapshot.Definition.Types[0].FieldBindings[0].Name = "成本"
	snapshot.Definition.Types[0].FieldBindings[1].Name = "其他字段"
	snapshot.Definition.Fields = nil
	fromProject := collectPermissionGroupUsage(snapshot, groupID)
	if !slices.Equal(fromDefinition, fromProject) {
		t.Fatalf("saved and materialized references differ: %+v / %+v", fromDefinition, fromProject)
	}

	permissions := make([]string, 0, len(fromProject))
	for _, reference := range fromProject {
		permissions = append(permissions, reference.Permission)
		if reference.TypeID != "delivery" || reference.TypeName != "交付项" {
			t.Fatalf("missing work item type on %+v", reference)
		}
	}
	slices.Sort(permissions)
	expected := []string{"archive", "batch_update", "conditional_row_visibility", "create", "delete", "export", "field_read", "field_write",
		"module_visibility", "recover", "restore", "team_workload", "transition", "type_read", "update"}
	if !slices.Equal(permissions, expected) {
		t.Fatalf("got permissions %v, want %v", permissions, expected)
	}

	// Incomplete saved drafts can keep a field binding without its label.
	snapshot.Definition.Types[0].FieldBindings[0].Name = ""
	snapshot.Modules = nil
	fieldReferences := 0
	for _, reference := range collectPermissionGroupUsage(snapshot, groupID) {
		if reference.TargetKind != "field" {
			continue
		}
		fieldReferences++
		if reference.TargetID != "cost" || reference.TargetName != "cost" {
			t.Fatalf("unresolved field lost its stable target: %+v", reference)
		}
	}
	if fieldReferences != 2 {
		t.Fatalf("unresolved field must retain both read and write references, got %d", fieldReferences)
	}
}
