package importexport

import (
	"strings"
	"testing"
)

func TestMediaManifestCanonicalPaths(t *testing.T) {
	for _, bad := range []string{"", "/root", "//server/share", "C:/a", "C:foo", "art/", "a\\\\b", "/a", "a/../b", "./a", "a/ ./b", "a/NUL\x00", "a/\nb", strings.Repeat("x", 4097)} {
		if got, ok := manifestPath(bad); ok {
			t.Errorf("path %q canonicalized to %q", bad, got)
		}
	}
	if got, ok := manifestPath("模型\\cafe\u0301.mov"); !ok || got != "模型/café.mov" {
		t.Fatalf("expected NFC and relative separators, got %q", got)
	}
}

func TestMediaManifestMappedCells(t *testing.T) {
	schema := minimalImportSchema()
	schema.addTarget(recordImportTarget{ID: "dir", Category: "field", FieldKind: "text", Writable: true})
	const a = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
	const b = "019b76da-a800-7afb-8cc7-19e3a0ae7725"
	manifest := MediaManifest{
		PathFieldID: "dir", SegmentMappings: []SegmentMapping{{Segment: 1, FieldID: "priority"}},
		Rows: []ManifestRow{{UploadID: a, RelativePath: "high/模型/cafe\u0301.mov", Description: "v1"}},
	}
	cols, rows, err := manifest.compile(schema)
	if err != nil || len(cols) != 3 || len(rows) != 1 || cols[1].Target != "dir" || cols[2].Target != "priority" ||
		strings.Join(rows[0].RawCells, ",") != "café.mov,high/模型,high" || rows[0].RowNumber != 1 || *rows[0].Description != "v1" {
		t.Fatalf("mapped cells: %+v %+v %v", cols, rows, err)
	}
	for _, bad := range []ManifestRow{
		{UploadID: a, RelativePath: "other.mov"},
		{UploadID: b, RelativePath: "high\\模型\\café.mov"},
		{UploadID: b, RelativePath: "../x"},
		{UploadID: b, RelativePath: "first.mov", Description: strings.Repeat("长", 4097)},
		{UploadID: b, RelativePath: "second.mov", Values: map[string]string{"dir": "overwrite"}},
		{UploadID: b, RelativePath: "third.mov", Values: map[string]string{"sys_media_versions": "untrusted"}},
	} {
		copyManifest := manifest
		copyManifest.Rows = []ManifestRow{manifest.Rows[0], bad}
		_, _, err := copyManifest.compile(schema)
		assertImportError(t, err, 422, "invalid_media_manifest")
		if !strings.Contains(err.Error(), "2") {
			t.Errorf("missing row number: %v", err)
		}
	}
	manifest.SegmentMappings = nil
	manifest.PathFieldID = ""
	_, _, err = manifest.compile(schema)
	assertImportError(t, err, 422, "invalid_media_manifest")
	manifest.IgnoreDirectories = true
	if _, rows, err = manifest.compile(schema); err != nil || len(rows[0].RawCells) != 1 {
		t.Fatalf("explicit ignore %v: %+v", err, rows)
	}
}
