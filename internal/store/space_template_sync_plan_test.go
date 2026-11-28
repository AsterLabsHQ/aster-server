package store

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestPlanSpaceTemplateSyncReconcilesActiveDefinitions(t *testing.T) {
	source := spaceImportPlanFixture(t)
	rollup := SpaceDefinitionRef{Kind: spaceDefinitionRollup, ID: "deliverable-count"}
	evidence := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "evidence"}
	target := SpaceConfiguration{Revision: 8,
		Types: []SpaceType{{ID: "notes", Key: "notes", Name: "本地备注类型"}},
		Fields: []SpaceField{
			{ID: "evidence", Key: "internal_due", Name: "本地截止日期", Kind: "date"},
			{ID: "local-notes", Key: "notes", Name: "说明", Kind: "text"},
		},
		Roles: []SpaceRole{{ID: "target-engineer", Key: "engineer", Name: "工程师", Multiple: true}},
	}
	rename := SpaceTemplateImportRename{SpaceDefinitionRef: evidence, TargetKey: "delivery_evidence", TargetName: "交付证据"}
	initial, _, preview, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{rollup}, []SpaceTemplateImportRename{rename})
	mustSpaceTemplateSyncPlan(t, err)
	initial.Revision = 9
	mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&initial))
	mappings, claims := syncPlanTestInitialState(t, preview, rename)
	initialFieldID := indexSpaceImportPlanItems(preview)[evidence].TargetID
	source.Types[0].Name = "新版来源需求"
	source.Types[0].FieldBindings = append(source.Types[0].FieldBindings, SpaceFieldBinding{FieldID: "notes"})
	source.Fields[0].Name = "新版证据定义"
	source.Fields = append(source.Fields, SpaceField{ID: "notes", Key: "notes", Name: "说明", Kind: "text"})
	source.Roles[0].Multiple = false
	source.Workflows[0].Transitions[0].FormID = ""
	originalForms := slices.Clone(source.Forms)
	source.Forms = nil
	mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&source))
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(source))

	next, imported, nextMappings, nextClaims, err := planSpaceTemplateSync(source, initial, []SpaceDefinitionRef{rollup}, mappings, claims, nil)
	mustSpaceTemplateSyncPlan(t, err)
	mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&next))
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(next))
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(imported))
	if next.Revision != 9 || len(next.Fields) != 3 || next.Fields[0].ID != "evidence" || next.Fields[0].Kind != "date" ||
		next.Fields[2].ID != initialFieldID || next.Fields[2].Name != rename.TargetName || next.Fields[2].Key != rename.TargetKey ||
		next.Types[0].ID != "notes" || next.Types[1].Name != source.Types[0].Name ||
		next.Types[1].FieldBindings[1].FieldID != "local-notes" || next.Types[1].RoleIDs[0] != "target-engineer" ||
		next.Roles[0].ID != "target-engineer" || next.Roles[0].Multiple || len(next.Forms) != 0 {
		t.Fatalf("reconciliation lost an unrelated or renamed definition: %+v", next)
	}
	form := SpaceDefinitionRef{Kind: spaceDefinitionForm, ID: "verification"}
	if slices.Contains(nextClaims, form) || !slices.ContainsFunc(nextMappings, func(mapping SpaceTemplateSyncMapping) bool {
		return mapping.SpaceDefinitionRef == form && mapping.TargetID == "verification"
	}) {
		t.Fatalf("removed dependency retained ownership or lost historical mapping: claims=%+v mappings=%+v", nextClaims, nextMappings)
	}

	source.Workflows[0].Transitions[0].FormID = "verification"
	source.Forms = originalForms
	again, _, laterMappings, laterClaims, err := planSpaceTemplateSync(source, next, []SpaceDefinitionRef{rollup}, nextMappings, nextClaims, nil)
	mustSpaceTemplateSyncPlan(t, err)
	if !slices.Contains(laterClaims, form) || again.Forms[0].ID != form.ID || again.Forms[0].TypeID != "request" ||
		again.Forms[0].Fields[0].FieldID != initialFieldID || !reflect.DeepEqual(nextMappings, laterMappings) {
		t.Fatalf("reintroducing a cyclic form changed its stable identity: %+v", again.Forms)
	}
}

func TestPlanSpaceTemplateSyncRejectsConflictsWithoutChanges(t *testing.T) {
	root := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "request"}
	for _, test := range []struct {
		name, code string
		target     SpaceField
		reserve    bool
	}{
		{"same ID with different field", "space_template_sync_conflict", SpaceField{ID: "notes", Key: "notes", Name: "说明", Kind: "number"}, false},
		{"equivalent definition claimed by another link", "space_template_sync_conflict", SpaceField{ID: "target-notes", Key: "notes", Name: "说明", Kind: "text"}, true},
		{"identical name in local catalogue", "space_template_sync_conflict", SpaceField{ID: "deadline", Key: "deadline", Name: "说明", Kind: "date"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := spaceImportPlanFixture(t)
			initial, _, items, err := planSpaceTemplateImport(source, SpaceConfiguration{Revision: 1, Fields: []SpaceField{test.target}}, []SpaceDefinitionRef{root}, nil)
			mustSpaceTemplateSyncPlan(t, err)
			mappings, claims := syncPlanTestInitialState(t, items)
			source.Types[0].FieldBindings = append(source.Types[0].FieldBindings, SpaceFieldBinding{FieldID: "notes"})
			source.Fields = append(source.Fields, SpaceField{ID: "notes", Key: "notes", Name: "说明", Kind: "text"})
			reserved := map[SpaceDefinitionRef]bool{{Kind: spaceDefinitionField, ID: test.target.ID}: test.reserve}
			before := initial.Fields[0]
			_, _, _, _, err = planSpaceTemplateSync(source, initial, []SpaceDefinitionRef{root}, mappings, claims, reserved)
			requireSpaceTemplateSyncPlanCode(t, err, test.code)
			if !reflect.DeepEqual(initial.Fields[0], before) {
				t.Fatalf("failed sync affected local config: %+v", initial)
			}
		})
	}

	source := spaceImportPlanFixture(t)
	_, _, _, _, err := planSpaceTemplateSync(source, SpaceConfiguration{}, []SpaceDefinitionRef{{Kind: spaceDefinitionType, ID: "missing"}}, nil, nil, nil)
	requireSpaceTemplateSyncPlanCode(t, err, "space_template_sync_source_missing")
	_, _, _, _, err = planSpaceTemplateSync(source, SpaceConfiguration{}, []SpaceDefinitionRef{root}, nil, []SpaceDefinitionRef{root}, nil)
	requireSpaceTemplateSyncPlanCode(t, err, "space_template_sync_ownership")
}

func syncPlanTestInitialState(t *testing.T, items []SpaceTemplateImportItem, renames ...SpaceTemplateImportRename) ([]SpaceTemplateSyncMapping, []SpaceDefinitionRef) {
	t.Helper()
	var mappings []SpaceTemplateSyncMapping
	var claims []SpaceDefinitionRef
	for _, item := range items {
		if item.Action == "conflict" {
			t.Fatalf("fixture contains unexpected conflict: %+v", item)
		}
		mapping := SpaceTemplateSyncMapping{SpaceDefinitionRef: item.SpaceDefinitionRef, TargetID: item.TargetID}
		for _, rename := range renames {
			if rename.SpaceDefinitionRef == item.SpaceDefinitionRef {
				mapping.TargetKey, mapping.TargetName = rename.TargetKey, rename.TargetName
			}
		}
		mappings = append(mappings, mapping)
		claims = append(claims, SpaceDefinitionRef{Kind: item.Kind, ID: item.TargetID})
	}
	return mappings, claims
}

func mustSpaceTemplateSyncPlan(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireSpaceTemplateSyncPlanCode(t *testing.T, err error, code string) {
	t.Helper()
	var problem *Error
	if !errors.As(err, &problem) || problem.Status != 409 || problem.Code != code {
		t.Fatalf("expected %s conflict, got %v", code, err)
	}
}
