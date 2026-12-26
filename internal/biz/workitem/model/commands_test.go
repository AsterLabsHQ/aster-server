package model

import (
	"encoding/json"
	"testing"
)

func TestRecordTypeChangePreviewHash(t *testing.T) {
	for _, preview := range []RecordTypeChangePreview{
		{Action: "blocked"},
		{Action: "change", PreviewHash: "expected"},
	} {
		raw, err := json.Marshal(preview)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		hash, present := fields["previewHash"]
		if present != (preview.Action == "change") || (present && string(hash) != `"expected"`) {
			t.Errorf("unexpected previewHash in %s", raw)
		}
	}
}
