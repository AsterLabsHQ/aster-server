package outbox_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

func TestReviewElementEventCatalogAndProjection(t *testing.T) {
	const sourceID = "019b76b1-5d7d-703e-8113-4eba4b56b34c"
	const childID = "019b76b1-5d7d-703e-8113-4eba4b56b34d"
	fields := []string{"workflowId", "nodeId", "deliverableId"}
	catalog := eventmodel.EventCatalog()
	for _, eventType := range []string{eventmodel.RecordReviewElementAddedEvent, eventmodel.RecordReviewElementTrimmedEvent} {
		index := slices.IndexFunc(catalog, func(item eventmodel.EventType) bool { return item.Type == eventType })
		if index < 0 {
			t.Fatalf("%s missing from the catalog", eventType)
		}
		item := catalog[index]
		required, _ := item.DataSchema["required"].([]string)
		if item.RequiredScope != "events:read" || !slices.Equal(required, fields) {
			t.Fatalf("unexpected catalog item: %+v", item)
		}
		event := eventmodel.ProjectEvent{
			EventID: "event", Type: eventType, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
			TenantID: "tenant", ProjectID: "project", Actor: eventmodel.ProjectEventActor{Kind: "member", MemberID: "private-member"},
			Resource: eventmodel.ProjectEventResource{Type: "work_item", ID: sourceID, Revision: 2},
		}
		for _, id := range []string{"", "legacy-child", sourceID, childID} {
			event.Data = map[string]any{"workflowId": "flow", "nodeId": "review", "deliverableId": id, "privateTitle": "hidden"}
			data, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			result, err := eventmodel.ProjectSubscriptionEvent(data)
			if id != childID {
				if err == nil {
					t.Fatalf("invalid child %q accepted by %s", id, eventType)
				}
				continue
			}
			if err != nil || len(result.Data) != len(fields) || result.Data["privateTitle"] != nil || result.Actor == nil ||
				result.Actor.Kind != "member" || result.Resource.ID != sourceID {
				t.Fatalf("%s projection = %+v, %v", eventType, result, err)
			}
		}
	}
}
