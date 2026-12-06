package store

import "testing"

func TestPanoramaRecordReadRevisionFollowsEffectiveState(t *testing.T) {
	view := PanoramaView{ID: "portfolio", rowRevision: 2, PanoramaViewInput: PanoramaViewInput{Sort: "title_asc"}}
	visible := []panoramaRecordReadSource{{ProjectID: "project", TypeID: "task"}}
	revision := func() PanoramaReadRevision {
		t.Helper()
		got, err := panoramaRecordReadRevision("scope", view, visible, PanoramaViewOperations{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	initial := revision()
	view.rowRevision++
	view.Sources = []PanoramaViewSource{{ProjectID: "hidden", TypeID: "task"}}
	if len(initial) != 64 || revision() != initial {
		t.Fatal("raw view changes altered the effective read revision")
	}
	visible[0].Mappings = []panoramaRecordReadMapping{{ColumnID: "label", FieldID: "title", Kind: "text"}}
	if revision() == initial {
		t.Fatal("effective source mapping did not alter the read revision")
	}
}
