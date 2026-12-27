package metrics

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestMetricDrilldownCursor(t *testing.T) {
	scope := recordQueryChecksum([]byte("scope"))
	state := recordQueryChecksum([]byte("state"))
	anchor := recordQueryChecksum([]byte("anchor"))
	check := func(position metricDrilldownCursor, record bool, current, code string) {
		t.Helper()
		raw, err := encodeMetricCursor(position)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeMetricOperationCursor(raw, scope, current, record)
		if code == "" {
			if err != nil || got != position {
				t.Fatalf("cursor round trip = %+v, %v", got, err)
			}
		} else if !errs.HasCode(err, code) {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	for _, record := range []bool{true, false} {
		position := metricDrilldownCursor{Scope: scope, State: state, ProjectID: "project", ID: recordQueryChecksum([]byte("object")), Anchor: anchor}
		if record {
			position.ID = "019232bc-0080-7000-8002-000000000001"
		}
		check(position, record, state, "")
		check(position, !record, state, "invalid_cursor")
		check(position, record, anchor, "stale_query_cursor")
		for _, field := range []*string{&position.Anchor, &position.State, &position.ProjectID, &position.ID, &position.Scope} {
			value := *field
			*field = "!"
			check(position, record, anchor, "invalid_cursor")
			*field = value
		}
	}
}
