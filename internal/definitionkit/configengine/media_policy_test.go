package configengine

import (
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
)

func TestMediaPolicyIsGeneratedAndRemapped(t *testing.T) {
	kind := ProjectWorkItemType{ID: "film", Key: "film", Name: "影片", RoleIDs: []string{"editor"}, VersionedMedia: true,
		MediaFieldPolicy: &configmodel.MediaFieldPolicy{ReadRoleIDs: []string{"editor"}, WriteRoleIDs: []string{"editor"}, ReadGroupIDs: []string{"studio"}, WriteGroupIDs: []string{"artists"}}}
	definition := ProjectDefinition{Types: []ProjectWorkItemType{kind}, Roles: []ProjectRoleDefinition{{ID: "editor", Key: "editor", Name: "剪辑"}}}
	if err := NormalizeProjectDefinition(&definition); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProjectPublication(definition); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSpacePermissionGroupReferences(definition, func([]string) (map[string]bool, error) {
		return map[string]bool{"studio": true}, nil
	}); err == nil {
		t.Fatal("missing media write group accepted")
	}
	config, err := NormalizeConfigWithCatalog(MaterializeProjectDefinition(definition), &definition)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Types[0].Fields) != 1 || len(definition.Types[0].FieldBindings) != 0 {
		t.Fatal("field should be generated only in runtime config")
	}
	config.Types[0].Fields = nil
	if _, err := NormalizeConfigWithCatalog(config, &definition); err == nil {
		t.Fatal("missing media field accepted")
	}
	rewritten := rewriteProjectImportDefinition(kind, "copy", "copy", "影片", func(category, id string) string {
		if category == projectDefinitionRole && id == "editor" {
			return "cut"
		}
		return id
	}).(ProjectWorkItemType)
	if !slices.Equal(rewritten.MediaFieldPolicy.ReadRoleIDs, []string{"cut"}) || !slices.Equal(rewritten.MediaFieldPolicy.WriteRoleIDs, []string{"cut"}) || kind.MediaFieldPolicy.ReadRoleIDs[0] != "editor" {
		t.Fatalf("role remapping mutated the source or lost the target policy: %+v", rewritten.MediaFieldPolicy)
	}
}

func TestMediaPolicyRejectsForgedBindings(t *testing.T) {
	for name, change := range map[string]func(*ProjectDefinition){
		"reserved-id":     func(d *ProjectDefinition) { d.Fields[0].ID = MediaFieldID },
		"reserved-key":    func(d *ProjectDefinition) { d.Fields[0].Key = MediaFieldID },
		"forged-kind":     func(d *ProjectDefinition) { d.Fields[0].Kind = MediaFieldKind },
		"name-collision":  func(d *ProjectDefinition) { d.Fields[0].Name = MediaFieldName },
		"hand-bound":      func(d *ProjectDefinition) { d.Types[0].FieldBindings[0].FieldID = MediaFieldID },
		"no-capability":   func(d *ProjectDefinition) { d.Types[0].VersionedMedia = false },
		"unbound-role":    func(d *ProjectDefinition) { d.Types[0].MediaFieldPolicy.ReadRoleIDs = []string{"missing"} },
		"duplicate-group": func(d *ProjectDefinition) { d.Types[0].MediaFieldPolicy.WriteGroupIDs = []string{"g", "g"} },
	} {
		t.Run(name, func(t *testing.T) {
			d := ProjectDefinition{Types: []ProjectWorkItemType{{ID: "film", Key: "film", Name: "影片", VersionedMedia: true,
				MediaFieldPolicy: &configmodel.MediaFieldPolicy{}, FieldBindings: []ProjectFieldBinding{{FieldID: "tag"}}}},
				Fields: []ProjectField{{ID: "tag", Key: "tag", Name: "标记", Kind: "text"}}}
			change(&d)
			if err := NormalizeProjectDefinition(&d); err == nil && ValidateProjectPublication(d) == nil {
				t.Fatal("invalid definition accepted")
			}
		})
	}
}
