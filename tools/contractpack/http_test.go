package contractpack

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestClosedResponsePropertyChanges(t *testing.T) {
	const spec = `openapi: 3.1.0
paths:
  /config:
    put:
      requestBody:
        content:
          application/json:
            schema:
              additionalProperties: false
              properties:
                config: {$ref: '#/components/schemas/Config'}
                INPUT: {type: string}
      responses:
        '200': {$ref: '#/components/responses/Result'}
    get:
      responses:
        '200': {$ref: '#/components/responses/Result'}
components:
  responses:
    Result:
      description: ok
      content:
        application/json:
          schema:
            properties:
              config: {$ref: '#/components/schemas/Config'}
              OUTPUT: {type: string}
  schemas:
    Config:
      additionalProperties: false
      properties:
        fields:
          type: array
          items:
            unevaluatedProperties: false
            allOf:
              - properties: {fixed: {}, NESTED: {}}
        FIELDS
`
	o := options(t)
	build := func(fields, name string) []byte {
		t.Helper()
		data := strings.NewReplacer("INPUT", name, "OUTPUT", name, "NESTED", name, "FIELDS", fields).Replace(spec)
		if err := os.WriteFile(filepath.Join(o.Root, "api", "openapi.yaml"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Pack(o, []string{"id"}, []Event{}); err != nil {
			t.Fatal(err)
		}
		if err := Verify(o.Out); err != nil {
			t.Fatal(err)
		}
		return readLayer(t, o.Out, "diff.json")
	}
	build("id: {type: string}\n        removed: {}", "old")
	o.Previous, o.Out = o.Out, t.TempDir()
	o.PreviousDigest = "sha256:" + strings.Repeat("c", 64)
	o.OASDiff = writeChangelog(t, "[]")
	raw := build("id: {type: integer}\n        z: {}\n        a: {}", "new")
	o.Out = t.TempDir()
	if !bytes.Equal(raw, build("a: {}\n        id: {type: integer}\n        z: {}", "new")) {
		t.Fatal("property order changed diff.json")
	}
	var diff report
	if err := json.Unmarshal(raw, &diff); err != nil {
		t.Fatal(err)
	}
	const path = "/components/schemas/Config"
	want := []Change{
		{Category: "http", Kind: "closed-response-property-added", Path: path, OperationID: new(string), Detail: `闭合响应对象新增属性 "a"`},
		{Category: "http", Kind: "closed-response-property-added", Path: path, OperationID: new(string), Detail: `闭合响应对象新增属性 "z"`},
		{Category: "http", Kind: "closed-response-property-added", Path: path + "/properties/fields/items/allOf/0", OperationID: new(string), Detail: `闭合响应对象新增属性 "new"`},
	}
	if !reflect.DeepEqual(diff.Changes, want) || !reflect.DeepEqual(diff.Breaking, want) {
		t.Fatalf("unexpected response changes: %s", raw)
	}
	diff.Breaking = diff.Breaking[1:]
	if err := diff.validate(&o.PreviousDigest); err == nil {
		t.Fatal("accepted nonbreaking addition to a closed response")
	}
}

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
