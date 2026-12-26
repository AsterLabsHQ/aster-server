package model

import (
	"encoding/json"
	"testing"
)

func TestCreateWorkItemPresetTitleOmission(t *testing.T) {
	for _, test := range []struct{ preset, title, want string }{
		{"", "Task", `{"typeId":"task","title":"Task"}`},
		{"preset", "", `{"typeId":"task","presetId":"preset"}`},
		{"preset", "Override", `{"typeId":"task","presetId":"preset","title":"Override"}`},
	} {
		raw, err := json.Marshal(CreateWorkItemInput{TypeID: "task", PresetID: test.preset, Title: test.title})
		if err != nil || string(raw) != test.want {
			t.Errorf("creation payload = %s, %v, want %s", raw, err, test.want)
		}
	}
}

func TestRecordTypeChangePreviewHash(t *testing.T) {
	assertRecordPreviewHash(t, RecordTypeChangePreview{Action: "blocked"}, false)
	assertRecordPreviewHash(t, RecordTypeChangePreview{Action: "change", PreviewHash: "expected"}, true)
}

func TestRecordMovePreviewHash(t *testing.T) {
	assertRecordPreviewHash(t, RecordMovePreview{}, false)
	assertRecordPreviewHash(t, RecordMovePreview{CanMove: true, PreviewHash: "expected"}, true)
}

func assertRecordPreviewHash(t *testing.T, preview any, wantHash bool) {
	t.Helper()
	raw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	hash, present := fields["previewHash"]
	if present != wantHash || (present && string(hash) != `"expected"`) {
		t.Errorf("unexpected previewHash in %s", raw)
	}
}
