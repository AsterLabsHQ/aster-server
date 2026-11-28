package store

import (
	"encoding/json"
	"testing"
	"time"
)

func TestProjectDefinitionRecordEventSource(t *testing.T) {
	data := map[string]any{"typeId": "task"}
	addRecordDefinitionEventSource(data, Record{DefinitionSource: projectDefinitionSource("owning-project", 4)})
	event := SubscriptionEvent{
		ID: "created-event", Type: "work_item.created", SchemaVersion: 1,
		TenantID: "tenant-a", ProjectID: "owning-project", OccurredAt: time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC),
		Resource: SubscriptionEventResource{Type: "work_item", ID: "task-1", Revision: 1},
	}
	raw, err := json.Marshal(struct {
		SubscriptionEvent
		Data map[string]any `json:"data"`
	}{event, data})
	if err != nil {
		t.Fatal(err)
	}
	projected, err := projectSubscriptionEvent(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 2 || len(projected.Data) != 2 || string(projected.Data["definitionProjectRevision"]) != "4" {
		t.Fatalf("unexpected project-owned event provenance: event=%v public=%v", data, projected.Data)
	}
}

func TestCrossSpaceDefinitionDoesNotGrantProjectOwnedScope(t *testing.T) {
	shared := &SpaceRelease{SpaceReleaseSummary: SpaceReleaseSummary{Revision: 2}}
	template := &SpaceRelease{TemplateDefinitionSource: templateDefinitionSource("template-a", 2)}
	owned := &SpaceRelease{TemplateDefinitionSource: projectDefinitionSource("project-a", 2)}
	projectEndpoint := CrossSpaceRelationEndpoint{ProjectID: "project-a"}
	if !crossSpaceDefinitionMatchesEndpoint(shared, CrossSpaceRelationEndpoint{}) ||
		!crossSpaceDefinitionMatchesEndpoint(template, CrossSpaceRelationEndpoint{TemplateID: "template-a"}) ||
		!crossSpaceDefinitionMatchesEndpoint(owned, projectEndpoint) || crossSpaceDefinitionMatchesEndpoint(shared, projectEndpoint) ||
		crossSpaceDefinitionMatchesEndpoint(owned, CrossSpaceRelationEndpoint{ProjectID: "project-b"}) ||
		crossSpaceDefinitionMatchesEndpoint(owned, CrossSpaceRelationEndpoint{}) {
		t.Fatal("cross-space definition owner scopes do not match exactly")
	}
}
