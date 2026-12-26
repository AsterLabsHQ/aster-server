package search

import (
	"encoding/json"
	"slices"
	"testing"

	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
)

func TestAppendRecordTextDocuments(t *testing.T) {
	kinds := map[recordTextField]string{
		{"bug", "notes"}:    "rich_text",
		{"bug", "cleared"}:  "text",
		{"bug", "files"}:    "attachment",
		{"story", "notes"}:  "text",
		{"story", "points"}: "text",
	}
	names := map[string]string{"a": "设计稿_v2.pdf", "b": "报价.xlsx"}
	changes := []searchmodel.RecordTextInput{
		{
			ID: "one", TypeID: "bug", Title: "新标题", TitleChanged: true,
			FieldIDs: []string{"notes", "points", "cleared", "notes", "files"},
			Values:   map[string]json.RawMessage{"notes": json.RawMessage(`"**正文**"`), "points": json.RawMessage(`5`), "files": json.RawMessage(`["b","a"]`)},
		},
		{
			ID: "two", TypeID: "story", Title: "原标题", FieldIDs: []string{"notes"},
			Values: map[string]json.RawMessage{"notes": json.RawMessage(`"**正文**"`), "points": json.RawMessage(`"原值"`)},
		},
	}
	var got []searchDocumentWrite
	for _, change := range changes {
		var err error
		got, err = appendRecordTextDocuments(got, "tenant", "project", change, kinds, names)
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []searchDocumentWrite{
		{key: recordSearchKey("tenant", "project", "one", "title", ""), raw: "新标题"},
		{key: recordSearchKey("tenant", "project", "one", "description", "cleared")},
		{key: recordSearchKey("tenant", "project", "one", "description", "files"), fileNames: "报价.xlsx\n设计稿_v2.pdf"},
		{key: recordSearchKey("tenant", "project", "one", "description", "notes"), raw: "**正文**", rich: true},
		{key: recordSearchKey("tenant", "project", "two", "description", "notes"), raw: "**正文**"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("documents = %+v, want %+v", got, want)
	}
	if ids := changes[0].FieldIDs; !slices.Equal(ids, []string{"notes", "points", "cleared", "notes", "files"}) {
		t.Fatalf("changed input field order: %v", ids)
	}
	changes[1].Values["notes"] = json.RawMessage(`5`)
	if _, err := appendRecordTextDocuments(nil, "tenant", "project", changes[1], kinds, names); err == nil {
		t.Fatal("indexed a non-string text value")
	}
}
