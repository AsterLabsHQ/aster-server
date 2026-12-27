package event

import (
	"encoding/json"
	"testing"
)

func TestReadDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		access Access
		want   map[string]string
	}{
		{"work_item.created", Access{}, map[string]string{"ownerId": "", "typeId": `"delivery"`}},
		{"work_item.updated", Access{Fields: []string{"never-published"}}, map[string]string{"fieldIds": "[]", "titleChanged": "true"}},
		{RecordTypeChangedEvent, Access{Fields: []string{"priority"}, Dropped: []string{"severity"}},
			map[string]string{"previousTypeId": "", "previousWorkflowId": "", "previousStatus": "", "droppedFieldIds": "[]", "fieldIds": `["priority"]`}},
		{RecordTypeChangedEvent, Access{Previous: true, Dropped: []string{"severity", "later"}},
			map[string]string{"previousTypeId": `"bug"`, "droppedFieldIds": `["severity"]`, "fieldIds": "[]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f := snapshotExample(t, tc.name)
			sealed, err := CustomerSnapshot(snapshotJSON(t, e), f)
			if err != nil || sealed == nil {
				t.Fatalf("missing snapshot: %v", err)
			}
			raw := snapshotJSON(t, struct {
				Access
				Snapshot *SubscriptionEvent `json:"snapshot"`
			}{tc.access, sealed})
			got, err := ReadDelivery(raw, e.TenantID, e.ProjectID, e.ID, e.Type)
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range tc.want {
				if string(got.Data[key]) != want {
					t.Errorf("%s = %s, want %s", key, got.Data[key], want)
				}
			}
		})
	}

	e, f := snapshotExample(t, "work_item.updated")
	e.Data["titleChanged"] = json.RawMessage("false")
	sealed, err := CustomerSnapshot(snapshotJSON(t, e), f)
	if err != nil || sealed == nil {
		t.Fatalf("missing update: %v", err)
	}
	if _, err := ReadDelivery(snapshotJSON(t, map[string]any{"snapshot": sealed}), e.TenantID, e.ProjectID, e.ID, e.Type); err == nil {
		t.Fatal("empty update survived field revocation")
	}
	e, f = snapshotExample(t, "work_item.created")
	f.Related = RecordFacts{}
	sealed, err = CustomerSnapshot(snapshotJSON(t, e), f)
	if err != nil || sealed == nil {
		t.Fatalf("missing creation: %v", err)
	}
	got, err := ReadDelivery(snapshotJSON(t, map[string]any{"snapshot": sealed, "owner": true}), e.TenantID, e.ProjectID, e.ID, e.Type)
	if err != nil || got.Data["ownerId"] != nil {
		t.Fatal("later access changed the sealed owner reference")
	}
}

func TestReadSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*SubscriptionEvent)
	}{
		{"wrong event", func(e *SubscriptionEvent) { e.ID = "other" }},
		{"wrong tenant", func(e *SubscriptionEvent) { e.TenantID = "other" }},
		{"wrong project", func(e *SubscriptionEvent) { e.ProjectID = "other" }},
		{"wrong name", func(e *SubscriptionEvent) { e.Type = RecordRecoveredEvent }},
		{"private revision", func(e *SubscriptionEvent) { e.Resource.Revision = 1 }},
		{"private data", func(e *SubscriptionEvent) { e.Data["value"] = json.RawMessage("42") }},
		{"missing time", func(e *SubscriptionEvent) { delete(e.Data, "deletedAt") }},
		{"private actor", func(e *SubscriptionEvent) { e.Actor = &SubscriptionEventActor{Kind: "member"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f := snapshotExample(t, RecordDeletedEvent)
			sealed, err := CustomerSnapshot(snapshotJSON(t, e), f)
			if err != nil || sealed == nil {
				t.Fatalf("missing deletion: %v", err)
			}
			tc.change(sealed)
			if _, err := ReadSnapshot(snapshotJSON(t, sealed), e.TenantID, e.ProjectID, e.ID, e.Type); err == nil {
				t.Fatal("accepted invalid snapshot")
			}
		})
	}
}
