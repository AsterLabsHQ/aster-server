package outbox_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

func TestCrossSpaceLinkEventCatalogAndProjection(t *testing.T) {
	wantFields := []string{"relationId", "sourceProjectId", "sourceRecordId", "targetProjectId", "targetRecordId"}
	for _, eventType := range []string{"work_item.cross_space_linked", "work_item.cross_space_unlinked"} {
		t.Run(eventType, func(t *testing.T) {
			catalog := eventmodel.EventCatalog()
			index := slices.IndexFunc(catalog, func(entry eventmodel.EventType) bool { return entry.Type == eventType })
			if index < 0 {
				t.Fatal("cross-space link event missing from catalog")
			}
			entry := catalog[index]
			required, _ := entry.DataSchema["required"].([]string)
			if entry.RequiredScope != "events:read" || entry.SchemaVersion != 1 ||
				!slices.Equal(entry.Fields, wantFields) || !slices.Equal(required, wantFields) || len(entry.Example) != len(wantFields) {
				t.Fatalf("unexpected event catalog entry: %+v", entry)
			}

			event := eventmodel.SubscriptionEvent{
				ID: "event-a", Type: eventType, SchemaVersion: 1, OccurredAt: time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC),
				TenantID: "tenant-a", ProjectID: "target-project", Actor: &eventmodel.SubscriptionEventActor{Kind: "member", InstallationID: "private"},
				Resource: eventmodel.SubscriptionEventResource{Type: "cross_space_link", ID: "link-a"},
				Data: map[string]json.RawMessage{
					"relationId": json.RawMessage(`"relation-a"`), "sourceProjectId": json.RawMessage(`"source-project"`),
					"sourceRecordId": json.RawMessage(`"same-id"`), "targetProjectId": json.RawMessage(`"target-project"`),
					"targetRecordId": json.RawMessage(`"same-id"`), "targetTitle": json.RawMessage(`"private"`),
				},
			}
			project := func(event eventmodel.SubscriptionEvent) (eventmodel.SubscriptionEvent, error) {
				t.Helper()
				payload, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				return eventmodel.ProjectSubscriptionEvent(payload)
			}
			result, err := project(event)
			if err != nil || len(result.Data) != len(wantFields) || result.Data["targetTitle"] != nil ||
				result.Actor == nil || result.Actor.InstallationID != "" {
				t.Fatalf("unexpected public projection %+v, %v", result, err)
			}
			event.ProjectID = "other-project"
			if _, err := project(event); err == nil {
				t.Fatal("accepted an event scoped outside both projects")
			}
			event.ProjectID = "target-project"
			event.Resource.Revision = 1
			if _, err := project(event); err == nil {
				t.Fatal("accepted a cross-space link revision")
			}
			event.Resource.Revision = 0
			event.Data["sourceRecordId"] = json.RawMessage(`null`)
			if _, err := project(event); err == nil {
				t.Fatal("accepted an incomplete cross-space link event")
			}
		})
	}
}
