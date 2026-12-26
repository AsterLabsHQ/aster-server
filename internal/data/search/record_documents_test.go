package search

import (
	"encoding/json"
	"slices"
	"testing"

	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
)

func TestAppendRecordTextDocuments(t *testing.T) {
	rich := map[recordTextField]bool{
		{"bug", "notes"}:    true,
		{"bug", "cleared"}:  false,
		{"story", "notes"}:  false,
		{"story", "points"}: false,
	}
	changes := []searchmodel.RecordTextInput{
		{
			ID: "one", TypeID: "bug", Title: "新标题", TitleChanged: true,
			FieldIDs: []string{"notes", "points", "cleared", "notes"},
			Values:   map[string]json.RawMessage{"notes": json.RawMessage(`"**正文**"`), "points": json.RawMessage(`5`)},
		},
		{
			ID: "two", TypeID: "story", Title: "原标题", FieldIDs: []string{"notes"},
			Values: map[string]json.RawMessage{"notes": json.RawMessage(`"**正文**"`), "points": json.RawMessage(`"原值"`)},
		},
	}
	var got []searchDocumentWrite
	for _, change := range changes {
		var err error
		got, err = appendRecordTextDocuments(got, "tenant", "project", change, rich)
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []searchDocumentWrite{
		{key: recordSearchKey("tenant", "project", "one", "title", ""), raw: "新标题"},
		{key: recordSearchKey("tenant", "project", "one", "description", "cleared")},
		{key: recordSearchKey("tenant", "project", "one", "description", "notes"), raw: "**正文**", rich: true},
		{key: recordSearchKey("tenant", "project", "two", "description", "notes"), raw: "**正文**"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("documents = %+v, want %+v", got, want)
	}
	if ids := changes[0].FieldIDs; !slices.Equal(ids, []string{"notes", "points", "cleared", "notes"}) {
		t.Fatalf("changed input field order: %v", ids)
	}
	changes[1].Values["notes"] = json.RawMessage(`5`)
	if _, err := appendRecordTextDocuments(nil, "tenant", "project", changes[1], rich); err == nil {
		t.Fatal("indexed a non-string text value")
	}
}
