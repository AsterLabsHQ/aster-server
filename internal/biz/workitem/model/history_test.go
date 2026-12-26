package model

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestHistoryEventLinkTargets(t *testing.T) {
	link := HistoryEvent{
		Entry:        RecordHistoryEntry{ID: "event", Type: "work_item.linked"},
		ResourceType: "record_link",
		LinkSourceID: "a",
		LinkTargetID: "b",
	}
	visible := map[string]bool{"event": true}
	if got := link.Targets(nil, nil, nil); len(got) != 0 {
		t.Fatalf("hidden link returned %v", got)
	}
	if got := link.Targets(nil, visible, nil); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("link cursor order = %v", got)
	}
	if got := link.Targets(nil, visible, map[string]bool{"a": true}); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("restricted targets = %v", got)
	}
	link.LinkSourceID = link.LinkTargetID
	if got := link.Targets(nil, visible, nil); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("duplicate endpoints = %v", got)
	}
}

func TestHistoryEventUpdateVisibility(t *testing.T) {
	update := HistoryEvent{
		ResourceType: "work_item",
		Entry: RecordHistoryEntry{
			Type: "work_item.updated",
			Data: json.RawMessage(`{"titleChanged":false,"fieldIds":["private"]}`),
		},
	}
	readable := map[string]bool{"public": true}
	if update.VisibleUpdate(readable) || !update.VisibleUpdate(nil) {
		t.Fatal("private-only update must require unrestricted access")
	}
	update.Entry.Data = json.RawMessage(`{"titleChanged":false,"fieldIds":["private","public"]}`)
	if !update.VisibleUpdate(readable) {
		t.Fatal("missing public field update")
	}
	update.Entry.Data = json.RawMessage(`{"titleChanged":true,"fieldIds":["private"]}`)
	if !update.VisibleUpdate(readable) {
		t.Fatal("missing title change")
	}
	update.Entry.Type = "work_item.followed"
	if update.Allowed() || IsAllowedRecordHistoryEventType(update.Entry.Type) {
		t.Fatal("follower changes must remain private")
	}
}
