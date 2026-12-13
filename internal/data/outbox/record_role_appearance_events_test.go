package outbox_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

func TestRecordRoleAppearanceSubscriptionEventProjection(t *testing.T) {
	fields := []string{"activatedRoleIds", "deactivatedRoleIds"}
	catalog := eventmodel.EventCatalog()
	index := slices.IndexFunc(catalog, func(entry eventmodel.EventType) bool {
		return entry.Type == eventmodel.RecordRoleAppearanceChangedEvent
	})
	if index < 0 {
		t.Fatal("role appearance event missing from catalog")
	}
	entry := catalog[index]
	required, _ := entry.DataSchema["required"].([]string)
	if !slices.Equal(entry.Fields, fields) || !slices.Equal(required, fields) || entry.RequiredScope != "events:read" {
		t.Fatalf("unexpected role appearance catalog entry: %+v", entry)
	}

	event := eventmodel.ProjectEvent{
		EventID: "event", Type: eventmodel.RecordRoleAppearanceChangedEvent, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
		TenantID: "tenant", ProjectID: "project", Actor: eventmodel.ProjectEventActor{Kind: "member", MemberID: "private-member"},
		Resource: eventmodel.ProjectEventResource{Type: "work_item", ID: "record", Revision: 2},
	}
	for _, test := range []struct {
		name string
		data map[string]any
	}{
		{"required empty activated list", map[string]any{"deactivatedRoleIds": []string{"qa"}}},
		{"non-null deactivated list", map[string]any{"activatedRoleIds": []string{"qa"}, "deactivatedRoleIds": nil}},
		{"valid role identifiers", map[string]any{"activatedRoleIds": []string{"invalid role"}, "deactivatedRoleIds": []string{}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			event.Data = test.data
			payload, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := eventmodel.ProjectSubscriptionEvent(payload); err == nil {
				t.Fatal("malformed role appearance event reached the subscription")
			}
		})
	}

	event.Data = map[string]any{
		"activatedRoleIds": []string{"qa"}, "deactivatedRoleIds": []string{},
		"roleAssignments": map[string][]string{"qa": {"private-member"}},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := eventmodel.ProjectSubscriptionEvent(payload)
	if err != nil || len(projected.Data) != 2 || string(projected.Data["activatedRoleIds"]) != `["qa"]` ||
		string(projected.Data["deactivatedRoleIds"]) != `[]` || projected.Actor == nil || projected.Actor.Kind != "member" {
		t.Fatalf("unexpected role appearance subscription projection: %+v, %v", projected, err)
	}
}
