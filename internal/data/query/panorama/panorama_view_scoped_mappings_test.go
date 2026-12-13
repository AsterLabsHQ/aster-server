package panorama

import (
	"reflect"
	"testing"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

func TestPanoramaScopedMappingMergePreservesHiddenColumnsAndCells(t *testing.T) {
	first := PanoramaViewSource{ProjectID: "first", TypeID: "issue"}
	second := PanoramaViewSource{ProjectID: "second", TypeID: "issue"}
	firstKey, secondKey := panoramaSettingsSourceID(first), panoramaSettingsSourceID(second)
	access := panoramaSettingsMappingAccess{fields: panoramaSettingsVisibility{
		firstKey:  {"rank": {ID: "rank", Kind: "number"}, "size": {ID: "size", Kind: "number"}},
		secondKey: {"open": {ID: "open", Kind: "number"}},
	}}
	public := PanoramaViewColumnMapping{ProjectID: "first", TypeID: "issue", FieldID: "rank"}
	proposed := PanoramaViewColumnMapping{ProjectID: "first", TypeID: "issue", FieldID: "size"}
	private := PanoramaViewColumnMapping{ProjectID: "second", TypeID: "issue", FieldID: "private"}
	hiddenColumn := PanoramaViewColumn{ID: "hidden", Name: "Private settings", Mappings: []PanoramaViewColumnMapping{private}}
	stored := PanoramaView{
		PanoramaViewInput: PanoramaViewInput{Sources: []PanoramaViewSource{first, second}, Columns: []PanoramaViewColumn{
			{ID: "known", Name: "Rank", Mappings: []PanoramaViewColumnMapping{private, public}},
			hiddenColumn,
		}},
		ColumnKinds: map[string]string{"known": "number", "hidden": "number"},
	}
	projected := access.fields.viewProjection(stored)
	updated := []PanoramaViewColumn{{ID: "known", Name: "Size", Mappings: []PanoramaViewColumnMapping{proposed}}}
	got, kinds, err := mergePanoramaVisibleColumns(stored, projected, stored.Sources, updated, access)
	want := []PanoramaViewColumn{{ID: "known", Name: "Size", Mappings: []PanoramaViewColumnMapping{private, proposed}}, hiddenColumn}
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(kinds, stored.ColumnKinds) {
		t.Fatalf("expected visible edit and unchanged hidden settings, got %+v (%+v), %v", got, kinds, err)
	}
	unchanged, _, err := mergePanoramaVisibleColumns(stored, projected, stored.Sources, nil, access)
	if err != nil || !reflect.DeepEqual(unchanged, stored.Columns) {
		t.Fatalf("omitting columns changed their settings: %+v, %v", unchanged, err)
	}
	cleared, _, err := mergePanoramaVisibleColumns(stored, projected, stored.Sources, []PanoramaViewColumn{}, access)
	want = []PanoramaViewColumn{{ID: "known", Name: "Rank", Mappings: []PanoramaViewColumnMapping{private}}, hiddenColumn}
	if err != nil || !reflect.DeepEqual(cleared, want) {
		t.Fatalf("clearing visible cells changed hidden settings: %+v, %v", cleared, err)
	}
}

func TestPanoramaScopedMappingMergeGuardsUnknownSlotWithoutProbingOccupancy(t *testing.T) {
	first := PanoramaViewSource{ProjectID: "first", TypeID: "issue"}
	second := PanoramaViewSource{ProjectID: "second", TypeID: "issue"}
	firstKey, secondKey := panoramaSettingsSourceID(first), panoramaSettingsSourceID(second)
	access := panoramaSettingsMappingAccess{fields: panoramaSettingsVisibility{
		firstKey:  {"rank": {ID: "rank", Kind: "number"}},
		secondKey: {"open": {ID: "open", Kind: "number"}},
	}}
	public := PanoramaViewColumnMapping{ProjectID: "first", TypeID: "issue", FieldID: "rank"}
	protected := PanoramaViewColumnMapping{ProjectID: "second", TypeID: "issue", FieldID: "private"}
	requested := PanoramaViewColumnMapping{ProjectID: "second", TypeID: "issue", FieldID: "open"}
	sources := []PanoramaViewSource{first, second}
	column := PanoramaViewColumn{ID: "known", Name: "Rank", Mappings: []PanoramaViewColumnMapping{public}}
	change := PanoramaViewColumn{ID: "known", Name: "Rank", Mappings: []PanoramaViewColumnMapping{public, requested}}
	stored := PanoramaView{
		PanoramaViewInput: PanoramaViewInput{Sources: sources, Columns: []PanoramaViewColumn{column}},
		ColumnKinds:       map[string]string{"known": "number"},
	}
	_, _, emptyErr := mergePanoramaVisibleColumns(stored, access.fields.viewProjection(stored), sources, []PanoramaViewColumn{change}, access)
	stored.Columns[0].Mappings = []PanoramaViewColumnMapping{protected, public}
	projected := access.fields.viewProjection(stored)
	_, _, occupiedErr := mergePanoramaVisibleColumns(stored, projected, sources, []PanoramaViewColumn{change}, access)
	if emptyErr == nil || occupiedErr == nil || emptyErr.Error() != occupiedErr.Error() {
		t.Fatalf("unknown slot result depended on hidden occupancy: %v versus %v", emptyErr, occupiedErr)
	}
	access.completeSources = map[panoramaSettingsSourceKey]bool{secondKey: true}
	got, _, err := mergePanoramaVisibleColumns(stored, projected, sources, []PanoramaViewColumn{change}, access)
	if err != nil || !reflect.DeepEqual(got, []PanoramaViewColumn{change}) {
		t.Fatalf("source authority could not set its slot: %+v, %v", got, err)
	}
	newColumn := PanoramaViewColumn{Name: "New rank", Mappings: []PanoramaViewColumnMapping{requested}}
	got, kinds, err := mergePanoramaVisibleColumns(stored, projected, sources, []PanoramaViewColumn{column, newColumn}, access)
	if err != nil || len(got) != 2 || !platformid.IsValidUUIDv7(got[1].ID) || kinds[got[1].ID] != "number" ||
		!reflect.DeepEqual(got[1].Mappings, newColumn.Mappings) {
		t.Fatalf("new column did not receive a system UUIDv7: %+v (%+v), %v", got, kinds, err)
	}
}
