package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func mergeTestModules(t *testing.T, base, local, incoming []Module, resolutions map[ProjectTemplateUpgradeConflictKey]string) ([]Module, []ProjectTemplateUpgradeChange) {
	t.Helper()
	merged, changes, err := mergeProjectTemplateSection("modules", base, local, incoming,
		func(item Module) string { return item.ID }, func(item Module) string { return item.Name }, resolutions)
	if err != nil {
		t.Fatal(err)
	}
	return merged, changes
}

func TestProjectTemplateUpgradeMergeCarriesDisjointModuleChanges(t *testing.T) {
	base := []Module{
		{ID: "policy", TypeID: "bug", Name: "Policy", Icon: "old", VisibleGroupIDs: []string{"reviewers"}},
		{ID: "unchanged", TypeID: "bug", Name: "Unchanged"},
	}
	local := []Module{base[1], {ID: "custom", TypeID: "bug", Name: "Custom"}, base[0]}
	local[2].Name = "Project label"
	incoming := []Module{base[0], base[1], {ID: "appended", TypeID: "bug", Name: "Appended"}}
	incoming[0].DefaultViewID = "new-view"
	merged, changes := mergeTestModules(t, base, local, incoming, nil)
	if len(merged) != 4 {
		t.Fatalf("unexpected modules: %+v", merged)
	}
	if want := []string{"unchanged", "custom", "policy", "appended"}; !slices.Equal([]string{merged[0].ID, merged[1].ID, merged[2].ID, merged[3].ID}, want) {
		t.Fatalf("local order and incoming addition not preserved: %+v", merged)
	}
	if merged[2].Name != "Project label" || merged[2].DefaultViewID != "new-view" {
		t.Fatalf("disjoint edits not combined: %+v", merged[2])
	}
	wantChanges := []ProjectTemplateUpgradeChange{
		{Section: "modules", ID: "custom", Name: "Custom", Action: "preserve", Fields: []string{}},
		{Section: "modules", ID: "policy", Name: "Project label", Action: "update", Fields: []string{}},
		{Section: "modules", ID: "appended", Name: "Appended", Action: "add", Fields: []string{}},
		{Section: "modules", ID: "__template_order__", Name: "模块顺序", Action: "preserve", Fields: []string{"order"}},
	}
	if !reflect.DeepEqual(changes, wantChanges) {
		t.Fatalf("unexpected preview: %+v", changes)
	}
	merged[2].VisibleGroupIDs[0] = "different"
	if base[0].VisibleGroupIDs[0] != "reviewers" || local[2].VisibleGroupIDs[0] != "reviewers" || incoming[0].VisibleGroupIDs[0] != "reviewers" {
		t.Fatal("merged result aliases a source")
	}
}

func TestProjectTemplateUpgradeMergeAdoptsOneSidedLayout(t *testing.T) {
	a := Module{ID: "a", Name: "First"}
	b := Module{ID: "b", Name: "Second"}
	local := Module{ID: "local", Name: "Project only"}
	added := Module{ID: "new", Name: "New default"}
	merged, changes := mergeTestModules(t, []Module{a, b}, []Module{a, local, b}, []Module{b, a, added}, nil)
	if !reflect.DeepEqual(merged, []Module{b, local, a, added}) {
		t.Fatalf("one-sided template layout not adopted: %+v", merged)
	}
	if len(changes) != 3 || changes[2].Action != "update" || changes[2].ID != "__template_order__" ||
		!slices.Equal(changes[2].Fields, []string{"order"}) {
		t.Fatalf("layout update missing from preview: %+v", changes)
	}
}

func TestProjectTemplateUpgradeMergeResolvesConcurrentLayout(t *testing.T) {
	a := Module{ID: "a", Name: "First"}
	b := Module{ID: "b", Name: "Second"}
	c := Module{ID: "__template_order__", Name: "Third"}
	base, local, incoming := []Module{a, b, c}, []Module{b, a, c}, []Module{c, a, b}
	key := ProjectTemplateUpgradeConflictKey{Section: "modules", ID: "__template_order__1"}
	for _, choice := range []string{"", "local", "template"} {
		t.Run("choice="+choice, func(t *testing.T) {
			merged, changes := mergeTestModules(t, base, local, incoming, map[ProjectTemplateUpgradeConflictKey]string{key: choice})
			want := local
			if choice == "template" {
				want = incoming
			}
			if !reflect.DeepEqual(merged, want) || len(changes) != 1 || changes[0].Action != "conflict" ||
				changes[0].ID != key.ID || changes[0].Resolution != choice || !slices.Equal(changes[0].Fields, []string{"order"}) {
				t.Fatalf("unexpected layout conflict resolution: merged=%+v changes=%+v", merged, changes)
			}
		})
	}
}

func TestProjectTemplateUpgradeMergeResolvesOnlyConflictingFields(t *testing.T) {
	base := []Module{{ID: "list", TypeID: "bug", Name: "Initial", Icon: "old", VisibleGroupIDs: []string{"qa"}}}
	local := slices.Clone(base)
	local[0].Name = "Local"
	local[0].Icon = "local-icon"
	local[0].VisibleGroupIDs = []string{"qa", "developers"}
	incoming := slices.Clone(base)
	incoming[0].Name = "Template"
	incoming[0].Hidden = true
	incoming[0].VisibleGroupIDs = []string{"security", "qa"}

	for _, choice := range []string{"", "local", "template"} {
		t.Run("choice="+choice, func(t *testing.T) {
			merged, changes := mergeTestModules(t, base, local, incoming,
				map[ProjectTemplateUpgradeConflictKey]string{{Section: "modules", ID: "list"}: choice})
			want := local[0]
			if choice == "template" {
				want = incoming[0]
			}
			want.Icon, want.Hidden = "local-icon", true
			if !reflect.DeepEqual(merged, []Module{want}) {
				t.Fatalf("resolution dropped a disjoint edit or merged atomic array: %+v", merged)
			}
			if len(changes) != 1 || changes[0].Action != "conflict" || changes[0].Resolution != choice ||
				!slices.Equal(changes[0].Fields, []string{"name", "visibleGroupIds"}) {
				t.Fatalf("incorrect conflict fields: %+v", changes)
			}
		})
	}
}

func TestProjectTemplateUpgradeMergeTracksAddEditAndDeleteConflicts(t *testing.T) {
	item := func(id, name string) Module { return Module{ID: id, TypeID: "bug", Name: name} }
	base := []Module{
		item("local-deleted", "Original"), item("template-deleted", "Original"),
		item("unchanged-after-remove", "Original"), item("safe-removal", "Original"), item("equal-edit", "Original"),
	}
	local := []Module{
		item("template-deleted", "Edited locally"), item("safe-removal", "Original"),
		item("equal-edit", "New"), item("double-added", "Local add"),
	}
	incoming := []Module{
		item("local-deleted", "Edited by template"), item("unchanged-after-remove", "Original"),
		item("equal-edit", "New"), item("double-added", "Template add"),
	}
	merged, changes := mergeTestModules(t, base, local, incoming, map[ProjectTemplateUpgradeConflictKey]string{
		{Section: "modules", ID: "local-deleted"}:    "local",
		{Section: "modules", ID: "template-deleted"}: "template",
		{Section: "modules", ID: "double-added"}:     "template",
	})
	if !reflect.DeepEqual(merged, []Module{item("equal-edit", "New"), item("double-added", "Template add")}) {
		t.Fatalf("unexpected existence decisions: %+v", merged)
	}
	got := indexBy(changes, func(change ProjectTemplateUpgradeChange) string { return change.ID })
	if got["unchanged-after-remove"].Action != "preserve" || got["safe-removal"].Action != "remove" || len(changes) != 5 {
		t.Fatalf("incorrect existence actions: %+v", changes)
	}
	for _, key := range []string{"local-deleted", "template-deleted", "double-added"} {
		change := got[key]
		if change.Action != "conflict" || !slices.Equal(change.Fields, []string{"$"}) || change.Resolution == "" {
			t.Fatalf("incorrect existence conflict: %+v", change)
		}
	}
}

func TestProjectTemplateUpgradeMergeUsesJSONValuesWithoutLosingNumberPrecision(t *testing.T) {
	type definition struct {
		ID       string                     `json:"id"`
		Name     string                     `json:"name"`
		Settings map[string]json.RawMessage `json:"settings"`
	}
	item := func(settings string) definition {
		t.Helper()
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
			t.Fatal(err)
		}
		return definition{ID: "v", Name: "Configured view", Settings: parsed}
	}
	merged, changes, err := mergeProjectTemplateSection("sharedViews",
		[]definition{item(`{"count":9007199254740991,"group":{"condition":false}}`)},
		[]definition{item(`{"count":9007199254740992,"group":{"condition":false,"local":true}}`)},
		[]definition{item(`{"count":9007199254740993,"group":{"condition":false,"template":true}}`)},
		func(value definition) string { return value.ID }, func(value definition) string { return value.Name },
		map[ProjectTemplateUpgradeConflictKey]string{{Section: "sharedViews", ID: "v"}: "template"})
	if err != nil {
		t.Fatal(err)
	}
	if len(merged) != 1 || string(merged[0].Settings["count"]) != "9007199254740993" ||
		string(merged[0].Settings["group"]) != `{"condition":false,"local":true,"template":true}` ||
		len(changes) != 1 || !slices.Equal(changes[0].Fields, []string{"settings.count"}) {
		t.Fatalf("invalid exact JSON merge: merged=%+v changes=%+v", merged, changes)
	}
}
