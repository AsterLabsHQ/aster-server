package store

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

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

func TestPanoramaRecordCursorOmitsDatabaseRevisions(t *testing.T) {
	const workItem = "019232bc-0080-7000-8002-000000000001"
	row := panoramaQueryRow{recordQueryRow: recordQueryRow{}}
	row.ID, row.CreatedAt = workItem, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	order := recordQueryOrderFor("created_asc", SavedView{})
	raw, err := encodePanoramaViewCursor("scope", "state", order, row, "project")
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["viewRevision"] != nil || wire["configRevision"] != nil {
		t.Fatalf("cursor contains a database revision: %s", data)
	}
	cursor, err := decodePanoramaViewCursor(raw, "scope", "state", order)
	if err != nil || cursor.ID != workItem {
		t.Fatalf("round-trip cursor = %+v, %v", cursor, err)
	}
	if _, err := decodePanoramaViewCursor(raw, "scope", "changed", order); err == nil {
		t.Fatal("cursor was accepted after visible state changed")
	}
}
