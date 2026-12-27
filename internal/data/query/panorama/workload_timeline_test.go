package panorama

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
)

func TestWorkloadTimelineCursor(t *testing.T) {
	scope, state := recordQueryChecksum([]byte("scope")), recordQueryChecksum([]byte("state"))
	for _, tc := range []struct {
		scope, state string
		offset       int
		valid        bool
	}{
		{scope, state, 1, true},
		{scope, state, 0, false},
		{scope, state, panoramaquery.MaxPanoramaMetricObjects, false},
		{scope, "bad", 1, false},
		{"other", state, 1, false},
	} {
		raw, err := encodePanoramaWorkloadTimelineCursor(tc.scope, tc.state, tc.offset)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodePanoramaWorkloadTimelineCursor(raw, scope)
		if tc.valid {
			if err != nil || got.Offset != tc.offset || got.State != state {
				t.Fatalf("unexpected timeline cursor %+v, %v", got, err)
			}
		} else if !errs.HasCode(err, "invalid_cursor") {
			t.Errorf("invalid timeline cursor %+v returned %v", tc, err)
		}
	}
}
