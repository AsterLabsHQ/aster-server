package workitem

import (
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

func TestCrossProjectRecordCursor(t *testing.T) {
	input := workitemquery.CrossProjectRecordQueryInput{Projects: []workitemquery.CrossRecordProjectQuery{{ProjectID: "project"}}}
	position := crossProjectRecordCursor{
		Scope: recordQueryChecksum([]byte("scope")), Config: recordQueryChecksum([]byte("config")), Directory: recordQueryChecksum([]byte("directory")),
		ProjectID: "project", RecordID: "019232bc-0080-7000-8002-000000000001", CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	check := func(valid bool) {
		t.Helper()
		raw, err := encodeCrossProjectRecordCursor(position)
		if err != nil {
			t.Fatal(err)
		}
		input.Cursor = raw
		got, err := decodeCrossProjectRecordCursor(input, position.Scope)
		if valid {
			if err != nil || got != position {
				t.Fatalf("unexpected cross-project position %+v, %v", got, err)
			}
		} else if !errs.HasCode(err, "invalid_cursor") {
			t.Fatalf("invalid cross-project position %+v returned %v", position, err)
		}
	}
	check(true)
	input.Sort = &workitemquery.CrossProjectRecordSort{}
	check(false)
	position.SortRevision = strings.Repeat("a", 64)
	check(true)
	input.Sort = nil
	check(false)
	position.SortRevision = ""
	for _, field := range []*string{&position.ProjectID, &position.RecordID, &position.Config, &position.Directory} {
		value := *field
		*field = "!"
		check(false)
		*field = value
	}
}
