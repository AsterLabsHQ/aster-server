package event

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestImportCompletedCatalog(t *testing.T) {
	for _, entry := range EventCatalog() {
		if entry.Type != RecordImportCompletedEvent {
			continue
		}
		required := []string{"importId", "typeId", "status", "totalRows", "createdRows", "failedRows", "skippedRows"}
		if !slices.Equal(entry.DataSchema["required"].([]string), required) {
			t.Fatalf("legacy fields changed: %v", entry.DataSchema)
		}
		properties := entry.DataSchema["properties"].(map[string]any)
		for _, name := range []string{"mode", "updatedRows", "unchangedRows"} {
			if !slices.Contains(entry.Fields, name) || properties[name] == nil {
				t.Errorf("missing field %s", name)
			}
		}
		raw, err := json.Marshal(entry.Example)
		if err != nil {
			t.Fatal(err)
		}
		var example struct {
			ImportID      string
			Mode          string
			Status        string
			TotalRows     int
			CreatedRows   int
			UpdatedRows   int
			UnchangedRows int
			FailedRows    int
			SkippedRows   int
		}
		if err := json.Unmarshal(raw, &example); err != nil {
			t.Fatal(err)
		}
		if example.Mode != "update" || example.CreatedRows != 0 || example.Status != "partially_succeeded" ||
			example.TotalRows != example.UpdatedRows+example.UnchangedRows+example.FailedRows+example.SkippedRows {
			t.Fatalf("inconsistent update example: %s", raw)
		}
		envelope := SubscriptionEvent{
			ID: "event", Type: entry.Type, SchemaVersion: entry.SchemaVersion, OccurredAt: time.Now(),
			TenantID: "tenant", ProjectID: "project", Resource: SubscriptionEventResource{Type: "record_import", ID: example.ImportID},
			Data: entry.Example,
		}
		checkProjection := func(count int) {
			t.Helper()
			payload, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ProjectSubscriptionEvent(payload)
			if err != nil || len(got.Data) != count {
				t.Fatalf("projection of %s: %v, %v", payload, got.Data, err)
			}
		}
		checkProjection(10)
		delete(envelope.Data, "mode")
		delete(envelope.Data, "updatedRows")
		delete(envelope.Data, "unchangedRows")
		envelope.Data["createdRows"] = json.RawMessage("98")
		checkProjection(7)
		return
	}
	t.Fatal("missing import completion event")
}

func TestMoveCreationOriginIsInternal(t *testing.T) {
	for _, origin := range []string{`"move"`, `"import"`} {
		event := SubscriptionEvent{
			ID: "event", Type: "work_item.created", SchemaVersion: 1, OccurredAt: time.Now(),
			TenantID: "tenant", ProjectID: "project",
			Resource: SubscriptionEventResource{Type: "work_item", ID: "019b76b1-5d7d-703e-8113-4eba4b56b34e", Revision: 1},
			Data:     map[string]json.RawMessage{"typeId": json.RawMessage(`"story"`), "origin": json.RawMessage(origin)},
		}
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		scoped, err := ProjectScopedSubscriptionEvent(payload, event.TenantID, event.ProjectID, event.ID, event.Type)
		if err != nil || string(scoped.Data["origin"]) != origin {
			t.Fatalf("internal creation origin %s: %v, %v", origin, scoped.Data, err)
		}
		public, err := ProjectCustomerSubscriptionEvent(payload, event.TenantID, event.ProjectID, event.ID, event.Type)
		if err != nil || string(public.Data["typeId"]) != `"story"` {
			t.Fatalf("public creation event %s: %v, %v", origin, public.Data, err)
		}
		got, present := public.Data["origin"]
		if present != (origin == `"import"`) || (present && string(got) != origin) {
			t.Errorf("unexpected public creation origin for %s: %v", origin, public.Data)
		}
	}
}
