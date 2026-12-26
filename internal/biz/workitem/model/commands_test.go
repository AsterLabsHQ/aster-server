package model

import (
	"encoding/json"
	"testing"
)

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
