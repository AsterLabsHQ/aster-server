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
