package events_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/kernel/events"
)

func TestReviewIssueEventCatalogAndProjection(t *testing.T) {
	const sourceID = "019b76b1-5d7d-703e-8113-4eba4b56b34c"
	const issueID = "019b76b1-5d7d-703e-8113-4eba4b56b34d"
	fields := []string{"workflowId", "nodeId", "issueRecordId"}
	catalog := events.EventCatalog()
	index := slices.IndexFunc(catalog, func(item events.EventType) bool { return item.Type == events.RecordReviewIssueRaisedEvent })
	if index < 0 {
		t.Fatal("review issue event missing from catalog")
	}
	required, _ := catalog[index].DataSchema["required"].([]string)
	if !slices.Equal(required, fields) || catalog[index].RequiredScope != "events:read" {
		t.Fatalf("unexpected issue catalog: %+v", catalog[index])
	}
	event := events.ProjectEvent{
		EventID: "event", Type: events.RecordReviewIssueRaisedEvent, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
		TenantID: "tenant", ProjectID: "project", Actor: events.ProjectEventActor{Kind: "member", MemberID: "private-member"},
		Resource: events.ProjectEventResource{Type: "work_item", ID: sourceID, Revision: 2},
	}
	for _, id := range []string{"", "legacy-issue", sourceID, issueID} {
		event.Data = map[string]string{"workflowId": "flow", "nodeId": "review", "issueRecordId": id,
			"elementRecordId": "secret-element", "title": "secret title"}
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := events.ProjectSubscriptionEvent(data)
		if id != issueID {
			if err == nil {
				t.Fatalf("invalid issue %q accepted in the event", id)
			}
			continue
		}
		if err != nil || len(result.Data) != len(fields) || result.Data["title"] != nil || result.Data["elementRecordId"] != nil {
			t.Fatalf("review issue projection = %+v, %v", result, err)
		}
	}
}
