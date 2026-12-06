package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/eventkit"
)

func TestRecordQueryBusinessLineFilterNormalization(t *testing.T) {
	filter, err := normalizeBusinessLineFilter(&BusinessLineFilter{
		LineIDs: []string{"studio", "delivery", "studio"}, IncludeDescendants: true, IncludeUnassigned: true,
	})
	if err != nil || !slices.Equal(filter.LineIDs, []string{"delivery", "studio"}) || !filter.IncludeDescendants || !filter.IncludeUnassigned {
		t.Fatalf("business line selection was not canonical: %+v, %v", filter, err)
	}
	if filter, err := normalizeBusinessLineFilter(&BusinessLineFilter{IncludeUnassigned: true}); err != nil || !filter.IncludeUnassigned {
		t.Fatalf("business line filter rejected unassigned records: %+v, %v", filter, err)
	}
	tooMany := slices.Repeat([]string{"delivery"}, 41)
	for _, input := range []BusinessLineFilter{
		{}, {IncludeDescendants: true, IncludeUnassigned: true}, {LineIDs: []string{"delivery"}, RoutingKeys: []string{"delivery"}},
		{LineIDs: []string{"???"}}, {RoutingKeys: tooMany},
	} {
		_, err := normalizeBusinessLineFilter(&input)
		var domain *Error
		if !errors.As(err, &domain) || domain.Code != "invalid_business_line_filter" {
			t.Fatalf("invalid filter was accepted: %+v, %v", input, err)
		}
	}
}

func TestRecordQueryBusinessLineCursorScope(t *testing.T) {
	actor := Principal{TenantID: "tenant", MemberID: "member"}
	input := RecordQueryInput{BusinessLineID: "delivery"}
	if err := normalizeRecordQuery(&input); err != nil {
		t.Fatal(err)
	}
	firstScope, err := recordQueryFingerprint(actor, "project", input)
	if err != nil {
		t.Fatal(err)
	}
	order := recordQueryOrderFor(input.Sort, SavedView{})
	row := recordQueryRow{RecordQueryItem: RecordQueryItem{ID: "018fa000-0000-7000-8000-000000000001", CreatedAt: time.Now().UTC()}}
	cursor, err := encodeRecordQueryCursor(firstScope, 1, "", nil, order, row)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRecordQueryCursor(cursor, firstScope, 1, "", nil, order); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"operations", ""} {
		input.BusinessLineID = id
		scope, err := recordQueryFingerprint(actor, "project", input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeRecordQueryCursor(cursor, scope, 1, "", nil, order); err == nil {
			t.Fatalf("cursor accepted a different business line filter %q", id)
		}
	}
}

func TestRecordBusinessLineSubscriptionEventProjection(t *testing.T) {
	wantFields := []string{"previousBusinessLineId", "businessLineId"}
	entries := eventkit.EventCatalog()
	index := slices.IndexFunc(entries, func(entry eventkit.EventType) bool { return entry.Type == recordBusinessLineChangedEvent })
	if index < 0 {
		t.Fatal("business line change missing from event catalog")
	}
	entry := entries[index]
	if required, _ := entry.DataSchema["required"].([]string); !slices.Equal(required, wantFields) ||
		!slices.Equal(entry.Fields, wantFields) || entry.RequiredScope != ApplicationScopeEventsRead {
		t.Fatalf("unexpected business line change catalog entry: %+v", entry)
	}
	event := eventkit.SubscriptionEvent{
		ID: "event", Type: recordBusinessLineChangedEvent, SchemaVersion: 1, OccurredAt: time.Now().UTC(),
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
