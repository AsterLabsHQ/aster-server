package workitem

import (
	"errors"
	"slices"
	"testing"
	"time"

	queryviews "ones.local/backend/internal/app/query/views"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

func TestRecordQueryBusinessLineFilterNormalization(t *testing.T) {
	filter, err := normalizeRecordBusinessLineFilter(&BusinessLineFilter{
		LineIDs: []string{"studio", "delivery", "studio"}, IncludeDescendants: true, IncludeUnassigned: true,
	})
	if err != nil || !slices.Equal(filter.LineIDs, []string{"delivery", "studio"}) || !filter.IncludeDescendants || !filter.IncludeUnassigned {
		t.Fatalf("business line selection was not canonical: %+v, %v", filter, err)
	}
	if filter, err := normalizeRecordBusinessLineFilter(&BusinessLineFilter{IncludeUnassigned: true}); err != nil || !filter.IncludeUnassigned {
		t.Fatalf("business line filter rejected unassigned records: %+v, %v", filter, err)
	}
	tooMany := slices.Repeat([]string{"delivery"}, 41)
	for _, input := range []BusinessLineFilter{
		{}, {IncludeDescendants: true, IncludeUnassigned: true}, {LineIDs: []string{"delivery"}, RoutingKeys: []string{"delivery"}},
		{LineIDs: []string{"???"}}, {RoutingKeys: tooMany},
	} {
		_, err := normalizeRecordBusinessLineFilter(&input)
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Code != "invalid_business_line_filter" {
			t.Fatalf("invalid filter was accepted: %+v, %v", input, err)
		}
	}
}

func TestRecordQueryBusinessLineCursorScope(t *testing.T) {
	actor, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	input := RecordQueryInput{BusinessLineID: "delivery"}
	if err := normalizeRecordQuery(&input); err != nil {
		t.Fatal(err)
	}
	firstScope, err := recordQueryFingerprint(actor, "project", input)
	if err != nil {
		t.Fatal(err)
	}
	order := recordQueryOrderFor(input.Sort, queryviews.SavedView{})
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

func normalizeRecordBusinessLineFilter(filter *BusinessLineFilter) (*BusinessLineFilter, error) {
	input := RecordQueryInput{BusinessLineFilter: filter}
	if err := normalizeRecordQuery(&input); err != nil {
		return nil, err
	}
	return input.BusinessLineFilter, nil
}
