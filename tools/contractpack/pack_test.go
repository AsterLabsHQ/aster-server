package contractpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const source = "openapi: 3.1.0\r\n# 保留原文\r\n"

func options(t *testing.T) Options {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "api", "openapi.yaml"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return Options{
		Root: root, Out: filepath.Join(root, "first"),
		Commit: strings.Repeat("a", 40), CommittedAt: "2026-12-13T09:54:54+08:00",
		GoVersion: "go1.26.12", ORASVersion: "1.4.0", OASDiffVersion: "1.43.0",
	}
}

func descriptor(name string) Event {
	return Event{Name: name, SchemaVersion: 1, RequiredScope: "events:read", DataSchema: map[string]any{
		"type": "object", "required": []string{"id"}, "additionalProperties": false,
		"properties": map[string]any{"id": map[string]any{"type": "integer", "minimum": 1}},
	}}
}

func readLayer(t *testing.T, out, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCanonical(t *testing.T) {
	value := struct {
		Z string
		A map[string]any
	}{"中文 <&>", map[string]any{"z": false, "a": int64(9007199254740993)}}
	raw, err := canonical(value)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{
  "A": {
    "a": 9007199254740993,
    "z": false
  },
  "Z": "中文 <&>"
}
`
	if string(raw) != want {
		t.Fatalf("unexpected encoding %q", raw)
	}
}

func TestFirstArtifact(t *testing.T) {
	o := options(t)
	first := o.Out
	if err := Pack(o, []string{"b", "a", "b"}, []Event{descriptor("z"), descriptor("a")}); err != nil {
		t.Fatal(err)
	}
	o.Out = t.TempDir()
	if err := Pack(o, []string{"a", "b"}, []Event{descriptor("a"), descriptor("z")}); err != nil {
		t.Fatal(err)
	}
	if err := Verify(first); err != nil {
		t.Fatal(err)
	}
	if got := string(readLayer(t, first, "openapi.yaml")); got != source {
		t.Fatalf("changed source: %q", got)
	}
	if got := string(readLayer(t, first, "permissions.json")); got != "[\n  \"a\",\n  \"b\"\n]\n" {
		t.Fatalf("permissions: %q", got)
	}
	const initial = `{
  "base": null,
  "breaking": [],
  "changes": [],
  "schemaVersion": 1
}
`
	if got := string(readLayer(t, first, "diff.json")); got != initial {
		t.Fatalf("first diff: %s", got)
	}
	var m manifest
	if err := json.Unmarshal(readLayer(t, first, "manifest.json"), &m); err != nil {
		t.Fatal(err)
	}
	if m.PreviousDigest != nil || m.CommittedAt != "2026-12-13T01:54:54Z" || m.Commit != o.Commit ||
		m.EventVersion != 1 || m.Tools["go"] != o.GoVersion || m.Tools["oras"] != o.ORASVersion || m.Tools["oasdiff"] != o.OASDiffVersion {
		t.Fatalf("manifest: %+v", m)
	}
	for _, name := range []string{"manifest.json", "openapi.yaml", "permissions.json", "events.json", "diff.json"} {
		raw := readLayer(t, first, name)
		if !bytes.Equal(raw, readLayer(t, o.Out, name)) {
			t.Errorf("%s changed between builds", name)
		}
		if name != "manifest.json" && m.Files[name] != fmt.Sprintf("%x", sha256.Sum256(raw)) {
			t.Errorf("invalid hash for %s", name)
		}
	}
}

func next(t *testing.T) Options {
	t.Helper()
	o := options(t)
	var events []Event
	for _, name := range []string{"gone", "optional", "required", "scope", "type", "unchanged", "version"} {
		events = append(events, descriptor(name))
	}
	if err := Pack(o, []string{"keep", "remove"}, events); err != nil {
		t.Fatal(err)
	}
	o.Previous, o.Out = o.Out, t.TempDir()
	o.PreviousDigest = "sha256:" + strings.Repeat("c", 64)
	o.Commit = strings.Repeat("b", 40)
	return o
}

func TestChanges(t *testing.T) {
	o := next(t)
	o.OASDiff = "testdata/changelog.json"
	optional, required := descriptor("optional"), descriptor("required")
	for _, event := range []Event{optional, required} {
		event.DataSchema["properties"].(map[string]any)["key"] = map[string]any{"type": "string"}
	}
	required.DataSchema["required"] = []string{"id", "key"}
	scope, version, typ := descriptor("scope"), descriptor("version"), descriptor("type")
	scope.RequiredScope = "other:read"
	version.SchemaVersion++
	typ.DataSchema["properties"].(map[string]any)["id"] = map[string]any{"type": "string"}
	events := []Event{descriptor("unchanged"), descriptor("new"), optional, required, scope, typ, version}
	if err := Pack(o, []string{"keep", "add"}, events); err != nil {
		t.Fatal(err)
	}
	if err := Verify(o.Out); err != nil {
		t.Fatal(err)
	}
	var diff report
	if err := json.Unmarshal(readLayer(t, o.Out, "diff.json"), &diff); err != nil {
		t.Fatal(err)
	}
	if diff.Base == nil || *diff.Base != o.PreviousDigest {
		t.Fatal("missing OCI baseline")
	}
	keys := func(changes []Change) []string {
		var keys []string
		for _, c := range changes {
			keys = append(keys, c.Category+"/"+c.Path+"/"+c.Kind)
		}
		return keys
	}
	want := []string{
		"event/gone/removed", "event/new/added", "event/optional/schema-changed",
		"event/required/schema-breaking", "event/scope/schema-breaking", "event/type/schema-breaking", "event/version/schema-breaking",
		"http/GET /open/v1/records/api-deprecated", "http/GET /open/v1/records/{id}/response-property-type-changed",
		"http/POST /open/v1/records/api-added", "permission/add/added", "permission/remove/removed",
	}
	if got := keys(diff.Changes); !slices.Equal(got, want) {
		t.Errorf("changes: %v", got)
	}
	if got := keys(diff.Breaking); !slices.Equal(got, []string{want[0], want[3], want[4], want[5], want[6], want[8], want[11]}) {
		t.Errorf("breaking: %v", got)
	}
}

func TestEventCatalogVersions(t *testing.T) {
	o := options(t)
	first := descriptor("a")
	second := descriptor("b")
	changed := descriptor("b")
	changed.DataSchema["properties"].(map[string]any)["id"] = map[string]any{"type": "string"}
	for i, tc := range []struct {
		name   string
		events []Event
		want   int
	}{
		{"initial", []Event{first}, 1},
		{"add", []Event{first, second}, 2},
		{"same events in reverse order", []Event{second, first}, 2},
		{"remove", []Event{second}, 3},
		{"schema change", []Event{changed}, 4},
	} {
		if err := Pack(o, []string{fmt.Sprintf("perm-%d", i)}, tc.events); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := Verify(o.Out); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var c catalog
		if err := json.Unmarshal(readLayer(t, o.Out, "events.json"), &c); err != nil {
			t.Fatal(err)
		}
		if c.Version != tc.want {
			t.Fatalf("%s: catalog version = %d, want %d", tc.name, c.Version, tc.want)
		}
		o.Previous, o.Out = o.Out, t.TempDir()
		o.PreviousDigest = fmt.Sprintf("sha256:%064x", i+1)
	}
}

func TestEventSchemaChanges(t *testing.T) {
	event := func() (Event, map[string]any) {
		e := descriptor("revoked")
		item := map[string]any{
			"type": "object", "additionalProperties": false,
			"required": []string{"nodeId", "attempt"},
			"properties": map[string]any{
				"nodeId":      map[string]any{"type": []string{"string", "null"}},
				"attempt":     map[string]any{"type": "integer"},
				"description": map[string]any{"type": "string"},
			},
		}
		e.DataSchema["properties"].(map[string]any)["attempts"] = map[string]any{"type": "array", "items": item}
		return e, item
	}
	base, _ := event()
	o := options(t)
	if err := Pack(o, []string{"id"}, []Event{base}); err != nil {
		t.Fatal(err)
	}
	o.Previous, o.PreviousDigest = o.Out, "sha256:"+strings.Repeat("c", 64)
	for _, tc := range []struct {
		name, kind string
		edit       func(map[string]any)
	}{
		{"reordered required", "", func(item map[string]any) {
			item["required"] = []string{"attempt", "nodeId"}
		}},
		{"reordered nullable type", "", func(item map[string]any) {
			item["properties"].(map[string]any)["nodeId"].(map[string]any)["type"] = []string{"null", "string"}
		}},
		{"removed null", "schema-breaking", func(item map[string]any) {
			item["properties"].(map[string]any)["nodeId"].(map[string]any)["type"] = []string{"string"}
		}},
		{"nested description", "schema-changed", func(item map[string]any) {
			item["properties"].(map[string]any)["nodeId"].(map[string]any)["description"] = "节点"
		}},
		{"array item type", "schema-breaking", func(item map[string]any) {
			item["type"] = "string"
		}},
		{"field named description", "schema-breaking", func(item map[string]any) {
			item["properties"].(map[string]any)["description"] = map[string]any{"type": "integer"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, item := event()
			tc.edit(item)
			o.Out = t.TempDir()
			if err := Pack(o, []string{"id"}, []Event{e}); err != nil {
				t.Fatal(err)
			}
			current, err := load(o.Out)
			if err != nil {
				t.Fatal(err)
			}
			var diff report
			if err := json.Unmarshal(readLayer(t, o.Out, "diff.json"), &diff); err != nil {
				t.Fatal(err)
			}
			if tc.kind == "" {
				if len(diff.Changes) != 0 || len(diff.Breaking) != 0 || !bytes.Equal(readLayer(t, o.Previous, "events.json"), readLayer(t, o.Out, "events.json")) {
					t.Fatal("reordering changed catalog or report")
				}
				return
			}
			if current.catalog.Version != 2 {
				t.Fatalf("catalog version = %d, want 2", current.catalog.Version)
			}
			if len(diff.Changes) != 1 || diff.Changes[0].Kind != tc.kind {
				t.Fatalf("changes = %+v, want %s", diff.Changes, tc.kind)
			}
		})
	}
}

func TestRejectInvalidFirstEventVersion(t *testing.T) {
	o := next(t)
	var m manifest
	if err := json.Unmarshal(readLayer(t, o.Previous, "manifest.json"), &m); err != nil {
		t.Fatal(err)
	}
	m.EventVersion = 2
	events := bytes.Replace(readLayer(t, o.Previous, "events.json"), []byte(`"version": 1`), []byte(`"version": 2`), 1)
	m.Files["events.json"] = fmt.Sprintf("%x", sha256.Sum256(events))
	raw, err := canonical(m)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"events.json": events, "manifest.json": raw} {
		if err := os.WriteFile(filepath.Join(o.Previous, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Verify(o.Previous); err == nil {
		t.Fatal("accepted first artifact with eventVersion 2")
	}
}

func TestInvalidInputs(t *testing.T) {
	for name, edit := range map[string]func(*Options){
		"short commit":     func(o *Options) { o.Commit = "abc" },
		"uppercase":        func(o *Options) { o.Commit = strings.ToUpper(o.Commit) },
		"timestamp":        func(o *Options) { o.CommittedAt = "today" },
		"missing tool":     func(o *Options) { o.GoVersion = "" },
		"missing previous": func(o *Options) { o.Previous = "" },
		"missing digest":   func(o *Options) { o.PreviousDigest = "" },
		"invalid digest":   func(o *Options) { o.PreviousDigest = "sha256:bad" },
		"occupied output":  func(o *Options) { o.Out = o.Previous },
	} {
		t.Run(name, func(t *testing.T) {
			o := next(t)
			edit(&o)
			if err := Pack(o, []string{"id"}, []Event{descriptor("event")}); err == nil {
				t.Fatal("accepted invalid input")
			}
		})
	}
}

func TestChangedOpenAPIRequiresReport(t *testing.T) {
	o := next(t)
	if err := os.WriteFile(filepath.Join(o.Root, "api", "openapi.yaml"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Pack(o, []string{"id"}, []Event{descriptor("event")}); err == nil {
		t.Fatal("accepted changed OpenAPI without oasdiff")
	}
}

func TestRejectCorruptPrevious(t *testing.T) {
	for _, name := range []string{"manifest.json", "openapi.yaml", "permissions.json", "events.json", "diff.json"} {
		t.Run(name, func(t *testing.T) {
			o := next(t)
			path := filepath.Join(o.Previous, name)
			raw := readLayer(t, o.Previous, name)
			if err := os.WriteFile(path, append(raw, ' '), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := Verify(o.Previous); err == nil {
				t.Fatal("accepted tampered layer")
			}
			if err := Pack(o, []string{"id"}, []Event{descriptor("event")}); err == nil {
				t.Fatal("accepted tampered previous artifact")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := Verify(o.Previous); err == nil {
				t.Fatal("accepted missing layer")
			}
		})
	}
}

func TestRejectInvalidPreviousDiffWithMatchingHashes(t *testing.T) {
	o := next(t)
	var m manifest
	if err := json.Unmarshal(readLayer(t, o.Previous, "manifest.json"), &m); err != nil {
		t.Fatal(err)
	}
	m.PreviousDigest = &o.PreviousDigest
	for _, tc := range []struct {
		category, kind string
		breakingCount  int
	}{
		{"permission", "schema-changed", 0},
		{"event", "updated", 0},
		{"permission", "removed", 0},
		{"event", "removed", 0},
		{"event", "schema-breaking", 0},
		{"event", "schema-changed", 1},
		{"permission", "added", 1},
		{"event", "removed", 2},
	} {
		t.Run(fmt.Sprintf("%s/%s/%d", tc.category, tc.kind, tc.breakingCount), func(t *testing.T) {
			c := Change{Category: tc.category, Kind: tc.kind, Path: "item", Detail: "change"}
			diff := report{SchemaVersion: 1, Base: m.PreviousDigest, Changes: []Change{c}, Breaking: []Change{c, c}[:tc.breakingCount]}
			write := func(name string, v any) []byte {
				t.Helper()
				raw, err := canonical(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(o.Previous, name), raw, 0o644); err != nil {
					t.Fatal(err)
				}
				return raw
			}
			m.Files["diff.json"] = fmt.Sprintf("%x", sha256.Sum256(write("diff.json", diff)))
			write("manifest.json", m)
			if err := Verify(o.Previous); err == nil {
				t.Fatal("accepted invalid diff with matching hash")
			}
		})
	}
}
