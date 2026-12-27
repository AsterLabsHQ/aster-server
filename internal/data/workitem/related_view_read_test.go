package workitem

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRelatedViewContinuation(t *testing.T) {
	row := detailRelatedRow{
		detailRelatedRecordKey: detailRelatedRecordKey{ProjectID: "project", RecordID: "019232bc-0080-7000-8002-000000000001"},
		at:                     time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	scope, graph := recordQueryChecksum([]byte("scope")), recordQueryChecksum([]byte("graph"))
	for _, operations := range []bool{false, true} {
		raw, err := relatedViewContinuation(row, scope, graph, operations)
		if err != nil {
			t.Fatal(err)
		}
		value := base64.RawURLEncoding.EncodeToString(raw)
		pos, err := decodeDetailRelatedPosition(value, scope, graph, operations)
		if err != nil || pos.detailRelatedRecordKey != row.detailRelatedRecordKey ||
			(operations && pos.Digest != relatedViewOperationDigest(row)) ||
			(!operations && (pos.At == nil || !pos.At.Equal(row.at))) {
			t.Fatalf("unexpected related position %+v, %v", pos, err)
		}
		if _, err := decodeDetailRelatedPosition(value, scope, graph, !operations); !errs.HasCode(err, "invalid_cursor") {
			t.Fatalf("wrong query mode returned %v", err)
		}
		if _, err := decodeDetailRelatedPosition(value, graph, graph, operations); !errs.HasCode(err, "invalid_cursor") {
			t.Fatalf("wrong scope returned %v", err)
		}
		if _, err := decodeDetailRelatedPosition(value, scope, scope, !operations); !errs.HasCode(err, "stale_query_cursor") {
			t.Fatalf("changed settings returned %v", err)
		}
		pos.At, pos.Digest = &row.at, relatedViewOperationDigest(row)
		raw, err = json.Marshal(pos)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeDetailRelatedPosition(base64.RawURLEncoding.EncodeToString(raw), scope, scope, operations); !errs.HasCode(err, "invalid_cursor") {
			t.Fatalf("mixed anchors returned %v", err)
		}
	}
}
