package eventkit_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/eventkit"
)

func TestRecordBusinessLineSubscriptionEventProjection(t *testing.T) {
	wantFields := []string{"previousBusinessLineId", "businessLineId"}
	entries := eventkit.EventCatalog()
	index := slices.IndexFunc(entries, func(entry eventkit.EventType) bool { return entry.Type == eventkit.RecordBusinessLineChangedEvent })
	if index < 0 {
		t.Fatal("business line change missing from event catalog")
	}
	entry := entries[index]
	if required, _ := entry.DataSchema["required"].([]string); !slices.Equal(required, wantFields) ||
		!slices.Equal(entry.Fields, wantFields) || entry.RequiredScope != "events:read" {
		t.Fatalf("unexpected business line change catalog entry: %+v", entry)
	}
	event := eventkit.SubscriptionEvent{
		ID: "event", Type: eventkit.RecordBusinessLineChangedEvent, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
		TenantID: "tenant", ProjectID: "project", Resource: eventkit.SubscriptionEventResource{Type: "work_item", ID: "record", Revision: 2},
		Data: map[string]json.RawMessage{
			"previousBusinessLineId": json.RawMessage(`"delivery"`), "businessLineId": json.RawMessage(`null`),
			"privateName": json.RawMessage(`"unpublished"`),
		},
	}
	project := func() (eventkit.SubscriptionEvent, error) {
		t.Helper()
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return eventkit.ProjectSubscriptionEvent(payload)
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
