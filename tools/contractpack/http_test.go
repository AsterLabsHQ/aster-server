package contractpack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReportHTTP(t *testing.T) {
	data, err := ReportHTTP("testdata/changelog.json")
	if err != nil {
		t.Fatal(err)
	}
	var report map[string][]Change
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	create, get, list := "createRecord", "getRecord", "listRecords"
	want := []Change{
		{Category: "http", Kind: "api-deprecated", Path: "GET /open/v1/records", OperationID: &list, Detail: "api was deprecated"},
		{Category: "http", Kind: "response-property-type-changed", Path: "GET /open/v1/records/{id}", OperationID: &get,
			Detail: "the response property 'id' type changed from 'string' to 'integer'"},
		{Category: "http", Kind: "api-added", Path: "POST /open/v1/records", OperationID: &create, Detail: "api was added"},
	}
	if !reflect.DeepEqual(report, map[string][]Change{"breaking": want[1:2], "changes": want}) {
		t.Fatalf("unexpected HTTP report: %s", data)
	}
}

func writeChangelog(t *testing.T, text string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "changelog.json")
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestEmptyHTTPReport(t *testing.T) {
	for _, input := range []string{"null", "[]"} {
		data, err := ReportHTTP(writeChangelog(t, input))
		if err != nil || string(data) != "{\n  \"breaking\": [],\n  \"changes\": []\n}\n" {
			t.Fatalf("report for %s = %q, %v", input, data, err)
		}
	}
}

func TestHTTPDocumentChange(t *testing.T) {
	const input = `[{"id":"server-added","text":"server was added","level":1,"section":"servers"}]`
	changes, breaking, err := readHTTP(writeChangelog(t, input))
	if err != nil || len(changes) != 1 || len(breaking) != 0 {
		t.Fatalf("document change = %v, %v, %v", changes, breaking, err)
	}
	if c := changes[0]; c.Path != "servers" || c.OperationID == nil || *c.OperationID != "" {
		t.Fatalf("unexpected document location: %+v", c)
	}
}

func TestRejectMalformedChangelog(t *testing.T) {
	for _, input := range []string{
		"", "{}", "[{}]", "[] []", "[\"\xff\"]",
		`[{"id":"x","text":"y","level":4,"path":"/"}]`,
		`[{"id":"x","text":"y","level":3,"operation":"GET","section":"paths"}]`,
		`[{"id":"x","text":"y","level":1}]`,
	} {
		if _, err := ReportHTTP(writeChangelog(t, input)); err == nil {
			t.Errorf("accepted malformed changelog %q", input)
		}
	}
}
