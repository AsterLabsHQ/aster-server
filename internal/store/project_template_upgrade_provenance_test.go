package store

import (
	"reflect"
	"testing"
)

func TestInitialProjectTemplateUpgradeStatePreservesExcludedSections(t *testing.T) {
	parts := []string{templatePartModules}
	state := initialProjectTemplateUpgradeState(7, &parts)
	want := map[string]bool{templatePartTaskTemplates: true, templatePartSharedViews: true, templatePartAutomationTemplates: true}
	if !reflect.DeepEqual(state.Excluded, want) {
		t.Fatalf("excluded sections = %#v, want %#v", state.Excluded, want)
	}
	for _, section := range []string{templateUpgradeSpace, templatePartModules, templatePartTaskTemplates, templatePartSharedViews, templatePartAutomationTemplates} {
		if state.Revisions[section] != 7 {
			t.Errorf("%s revision = %d, want 7", section, state.Revisions[section])
		}
	}
}

func TestReconcileLegacyTemplateViewsUsesEvidence(t *testing.T) {
	first := templateViewSnapshot{SourceID: "template-first", ViewInput: ViewInput{Name: "Old first", Visibility: "shared", Mode: "list"}}
	second := templateViewSnapshot{SourceID: "template-second", ViewInput: ViewInput{Name: "Old second", Visibility: "shared", Mode: "list"}}
	find := func(view ViewInput, revision int64) SavedView {
		view.Revision = revision
		return SavedView{ViewInput: view}
	}

	for _, candidate := range []struct {
		name string
		view SavedView
	}{
		{"edited", find(ViewInput{Name: "Local edit", Visibility: "shared", Mode: "board"}, 2)},
		{"deleted", SavedView{}},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			candidates := map[string]SavedView{"project-first": find(first.ViewInput, 1), "project-second": candidate.view}
			got := map[string]string{}
			if !reconcileLegacyTemplateViews(got, []templateViewSnapshot{second, first}, candidates) {
				t.Fatal("one unknown initial identity should be recoverable by elimination")
			}
			want := map[string]string{"template-first": "project-first", "template-second": "project-second"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("map = %#v, want %#v", got, want)
			}
		})
	}

	t.Run("edited settings are not used to match", func(t *testing.T) {
		candidates := map[string]SavedView{"project-first": find(first.ViewInput, 2), "project-second": find(second.ViewInput, 2)}
		got := map[string]string{}
		if reconcileLegacyTemplateViews(got, []templateViewSnapshot{first, second}, candidates) || len(got) != 0 {
			t.Fatalf("ambiguous edited views were matched: %#v", got)
		}
	})

	t.Run("identical source settings are ambiguous", func(t *testing.T) {
		second.ViewInput = first.ViewInput
		candidates := map[string]SavedView{"project-first": find(first.ViewInput, 1), "project-second": SavedView{}}
		got := map[string]string{}
		if reconcileLegacyTemplateViews(got, []templateViewSnapshot{first, second}, candidates) || len(got) != 0 {
			t.Fatalf("identical source views were matched: %#v", got)
		}
	})

	t.Run("missing legacy history is ambiguous", func(t *testing.T) {
		candidates := map[string]SavedView{}
		got := map[string]string{}
		if reconcileLegacyTemplateViews(got, []templateViewSnapshot{first}, candidates) || len(got) != 0 {
			t.Fatalf("view without legacy history was matched: %#v", got)
		}
	})
}
