package panorama

import (
	"reflect"
	"testing"
)

func TestPanoramaSettingsProjectsMappingsIndependentlyOfSource(t *testing.T) {
	visible := PanoramaViewSource{ProjectID: "visible", TypeID: "task"}
	hidden := PanoramaViewSource{ProjectID: "hidden", TypeID: "task"}
	publicMapping := PanoramaViewColumnMapping{ProjectID: visible.ProjectID, TypeID: visible.TypeID, FieldID: "priority"}
	protectedMapping := PanoramaViewColumnMapping{ProjectID: visible.ProjectID, TypeID: visible.TypeID, FieldID: "private"}
	hiddenMapping := PanoramaViewColumnMapping{ProjectID: hidden.ProjectID, TypeID: hidden.TypeID, FieldID: "priority"}
	view := PanoramaView{
		PanoramaViewInput: PanoramaViewInput{
			Sources: []PanoramaViewSource{hidden, visible},
			Columns: []PanoramaViewColumn{
				{ID: "priority", Mappings: []PanoramaViewColumnMapping{hiddenMapping, publicMapping}},
				{ID: "protected", Mappings: []PanoramaViewColumnMapping{protectedMapping}},
			},
		},
		ColumnKinds: map[string]string{"priority": "number", "protected": "text"},
	}
	visibility := panoramaSettingsVisibility{
		panoramaSettingsSourceID(visible): {"priority": {ID: "priority", Kind: "number"}},
	}
	projected := visibility.viewProjection(view)
	if !reflect.DeepEqual(projected.Sources, []PanoramaViewSource{visible}) {
		t.Fatalf("protected mapping changed readable source: %+v", projected.Sources)
	}
	if !reflect.DeepEqual(projected.Columns, []PanoramaViewColumn{{ID: "priority", Mappings: []PanoramaViewColumnMapping{publicMapping}}}) {
		t.Fatalf("unexpected visible columns: %+v", projected.Columns)
	}
	if len(view.Sources) != 2 || len(view.Columns) != 2 || len(view.Columns[0].Mappings) != 2 {
		t.Fatalf("projection mutated persisted inputs: %+v", view)
	}
}

func TestPanoramaSettingsScopedSourceReplacementPreservesProtectedSources(t *testing.T) {
	first := PanoramaViewSource{ProjectID: "first", TypeID: "task"}
	hidden := PanoramaViewSource{ProjectID: "outside-grant", TypeID: "task"}
	second := PanoramaViewSource{ProjectID: "second", TypeID: "task"}
	fresh := PanoramaViewSource{ProjectID: "fresh", TypeID: "task"}
	before := []PanoramaViewSource{first, hidden, second}
	visible := []PanoramaViewSource{first, second}
	proposed := []PanoramaViewSource{second, fresh, first}
	want := []PanoramaViewSource{second, hidden, fresh, first}
	got := mergePanoramaVisibleSources(before, visible, proposed)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("protected source or requested order changed: got %+v, want %+v", got, want)
	}
}
