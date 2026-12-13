package outbox_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

func TestRecordBusinessLineSubscriptionEventProjection(t *testing.T) {
	wantFields := []string{"previousBusinessLineId", "businessLineId"}
	entries := eventmodel.EventCatalog()
	index := slices.IndexFunc(entries, func(entry eventmodel.EventType) bool { return entry.Type == eventmodel.RecordBusinessLineChangedEvent })
	if index < 0 {
		t.Fatal("business line change missing from event catalog")
	}
	entry := entries[index]
	if required, _ := entry.DataSchema["required"].([]string); !slices.Equal(required, wantFields) ||
		!slices.Equal(entry.Fields, wantFields) || entry.RequiredScope != "events:read" {
		t.Fatalf("unexpected business line change catalog entry: %+v", entry)
	}
	event := eventmodel.SubscriptionEvent{
		ID: "event", Type: eventmodel.RecordBusinessLineChangedEvent, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
		TenantID: "tenant", ProjectID: "project", Resource: eventmodel.SubscriptionEventResource{Type: "work_item", ID: "record", Revision: 2},
		Data: map[string]json.RawMessage{
			"previousBusinessLineId": json.RawMessage(`"delivery"`), "businessLineId": json.RawMessage(`null`),
			"privateName": json.RawMessage(`"unpublished"`),
		},
	}
	project := func() (eventmodel.SubscriptionEvent, error) {
		t.Helper()
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return eventmodel.ProjectSubscriptionEvent(payload)
	}
	result, err := project()
	if err != nil || len(result.Data) != len(wantFields) || string(result.Data["previousBusinessLineId"]) != `"delivery"` || string(result.Data["businessLineId"]) != `null` {
		t.Fatalf("unexpected clear assignment projection: %+v, %v", result, err)
	}
	delete(event.Data, "businessLineId")
	if _, err := project(); err == nil {
		t.Fatal("business line change accepted missing current ID")
	}
	event.Type = "work_item.created"
	event.Data["businessLineId"] = json.RawMessage(`"delivery"`)
	result, err = project()
	if err != nil || len(result.Data) != 1 || string(result.Data["businessLineId"]) != `"delivery"` {
		t.Fatalf("unexpected create assignment projection: %+v, %v", result, err)
	}
}
