package workitem

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

func TestRecordChangeCursorScope(t *testing.T) {
	scope := func(subject authz.Subject, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		value, err := recordQueryFingerprint(subject, "project", workitemquery.RecordQueryInput{})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	reader := scope(authz.NewMemberSubject("tenant", "reader"))
	app := scope(authz.NewInstallationSubject("tenant", "app", "installation"))
	for _, anchor := range [][]byte{nil, bytes.Repeat([]byte{1}, sha256.Size)} {
		cursor, err := encodeRecordChangeCursor(reader, anchor)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := decodeRecordChangeCursor(cursor, reader); err != nil || !bytes.Equal(got, anchor) {
			t.Fatalf("anchor = %x, %v", got, err)
		}
		for _, other := range []string{
			scope(authz.NewMemberSubject("other", "reader")),
			scope(authz.NewMemberSubject("tenant", "other")),
			app,
		} {
			if _, err := decodeRecordChangeCursor(cursor, other); err == nil {
				t.Fatal("cursor crossed reader scope")
			}
		}
	}
	cursor, err := encodeRecordChangeCursor(app, bytes.Repeat([]byte{2}, sha256.Size))
	if err != nil {
		t.Fatal(err)
	}
	other := scope(authz.NewInstallationSubject("tenant", "app", "other"))
	if _, err := decodeRecordChangeCursor(cursor, other); err == nil {
		t.Fatal("cursor crossed installation scope")
	}
	for _, malformed := range []string{cursor[:len(cursor)-1], cursor + "\n", strings.Repeat("A", 513)} {
		if _, err := decodeRecordChangeCursor(malformed, app); err == nil {
			t.Fatal("accepted a malformed cursor")
		}
	}
}

func TestRecordChangeEventNamesItsItems(t *testing.T) {
	const a, b, c = "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4a", "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4b", "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4c"
	for name, test := range map[string]struct {
		event recordChangeEvent
		want  []string
	}{
		"item":           {recordChangeEvent{resourceType: "work_item", resourceID: a, details: []byte(`{"parentId":"` + b + `"}`)}, []string{a}},
		"plan":           {recordChangeEvent{resourceType: "work_item_plan", resourceID: a}, []string{a}},
		"comment":        {recordChangeEvent{resourceType: "record_comment", resourceID: b, details: []byte(`{"recordId":"` + a + `"}`)}, []string{a}},
		"link":           {recordChangeEvent{resourceType: "record_link", resourceID: c, details: []byte(`{"relationId":"r","sourceId":"` + a + `","targetId":"` + b + `"}`)}, []string{a, b}},
		"space link":     {recordChangeEvent{resourceType: "cross_space_link", details: []byte(`{"sourceRecordId":"` + a + `","targetRecordId":"` + b + `"}`)}, []string{a, b}},
		"task node":      {recordChangeEvent{resourceType: "work_item_node_task", resourceID: b, details: []byte(`{"ownerId":"` + a + `"}`)}, []string{a}},
		"work time":      {recordChangeEvent{resourceType: "work_time_entry", resourceID: b, details: []byte(`{"workItemId":"` + a + `"}`)}, []string{a}},
		"template":       {recordChangeEvent{resourceType: "task_template_application", details: []byte(`{"parentId":"` + a + `","taskIds":["` + b + `","` + c + `"]}`)}, []string{b, c, a}},
		"import":         {recordChangeEvent{resourceType: "record_import", resourceID: a, details: []byte(`{"importId":"` + a + `"}`)}, nil},
		"configuration":  {recordChangeEvent{resourceType: "project_config", resourceID: "project", details: []byte(`{}`)}, nil},
		"unexpected ids": {recordChangeEvent{resourceType: "record_comment", details: []byte(`{"recordId":"record"}`)}, []string{}},
	} {
		got, err := test.event.recordIDs()
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("%s: got %v, %v, want %v", name, got, err, test.want)
		}
	}
	if _, err := (recordChangeEvent{resourceType: "record_link", details: []byte(`[]`)}).recordIDs(); err == nil {
		t.Error("malformed details are accepted")
	}
}
