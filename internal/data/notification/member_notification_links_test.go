package notification

import (
	"encoding/json"
	"testing"
)

func TestRecordImportNotificationCounters(t *testing.T) {
	for _, tc := range []struct {
		mode, status string
		created      int
		updated      int
		failed       int
		wantUpdated  string
		wantSame     string
	}{
		{"create", "succeeded", 1, 0, 0, "", ""},
		{"update", "succeeded", 0, 1, 0, "1", "0"},
		{"update", "failed", 0, 0, 1, "0", "0"},
	} {
		t.Run(tc.mode+"/"+tc.status, func(t *testing.T) {
			content := recordImportNotificationContent("project", "import", tc.mode, tc.status, "file.csv", 1, tc.created, tc.updated, 0, tc.failed, 0)
			raw, err := json.Marshal(content.ImportResult)
			if err != nil {
				t.Fatal(err)
			}
			var result map[string]json.RawMessage
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatal(err)
			}
			if string(result["updatedRows"]) != tc.wantUpdated || string(result["unchangedRows"]) != tc.wantSame {
				t.Fatalf("unexpected counters in %s", raw)
			}
		})
	}
}
