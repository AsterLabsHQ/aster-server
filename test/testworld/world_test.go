package testworld

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestCaptureComparesEveryObservablePage(t *testing.T) {
	pair := func(extra string) []Response {
		t.Helper()
		query := Query{
			Pagination: Pagination{CursorField: "nextCursor"},
			Fetch: func(cursor string) (Response, error) {
				if cursor == "" {
					return Response{Status: 200, Body: []byte(`{"items":[1],"nextCursor":"page-2"}`)}, nil
				}
				if cursor != "page-2" {
					return Response{}, fmt.Errorf("unexpected cursor %q", cursor)
				}
				return Response{Status: 200, Body: []byte(`{"items":[2]` + extra + `}`)}, nil
			},
		}
		pages, err := Capture(query)
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 2 {
			t.Fatalf("got %d requests instead of two", len(pages))
		}
		return pages
	}
	before := pair("")
	if err := Equal(before, pair("")); err != nil {
		t.Fatal(err)
	}
	// The second world deliberately omits a filter on the second page.
	if err := Equal(before, pair(`,"hiddenCount":1`)); err == nil || !strings.Contains(err.Error(), "page 2 response body") {
		t.Fatalf("filter removal on the second page was not detected: %v", err)
	}
}

func TestCaptureFollowsOpaqueCursorAndProbesFeedTerminal(t *testing.T) {
	run := func(nonce byte, size int, last string) []Response {
		t.Helper()
		seal := func(page byte) string {
			return base64.RawURLEncoding.EncodeToString(append(make([]byte, size), nonce, page))
		}
		firstCursor, lastCursor := seal(1), seal(2)
		query := Query{
			Pagination: Pagination{CursorField: "nextCursor", MoreField: "hasMore", Opaque: true},
			Fetch: func(cursor string) (Response, error) {
				var body string
				switch cursor {
				case "":
					body = fmt.Sprintf(`{"items":[1],"nextCursor":%q,"hasMore":true}`, firstCursor)
				case firstCursor:
					body = fmt.Sprintf(`{"items":[2],"nextCursor":%q,"hasMore":false}`, lastCursor)
				case lastCursor:
					body = fmt.Sprintf(`{"items":[%s],"nextCursor":%q,"hasMore":false}`, last, lastCursor)
				default:
					return Response{}, fmt.Errorf("wrong cursor for this world")
				}
				return Response{Status: 200, Body: []byte(body)}, nil
			},
		}
		pages, err := Capture(query)
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 3 {
			t.Fatalf("expected two pages and one terminal probe, got %d requests", len(pages))
		}
		return pages
	}
	before := run(10, 3, "")
	if err := Equal(before, run(20, 3, "")); err != nil {
		t.Fatal(err)
	}
	if err := Equal(before, run(20, 4, "")); err == nil {
		t.Fatal("cursor length change was not detected")
	}
	if err := Equal(before, run(20, 3, "3")); err == nil {
		t.Fatal("new items after terminal cursor were not detected")
	}
}

func TestCaptureComparesErrorExceptRequestID(t *testing.T) {
	run := func(status int, code, id string) []Response {
		t.Helper()
		pages, err := Capture(Query{Fetch: func(string) (Response, error) {
			body := fmt.Sprintf(`{"code":%q,"message":"error","requestId":%q}`, code, id)
			return Response{Status: status, ContentType: "application/json", Body: []byte(body)}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		return pages
	}
	idA, idB := strings.Repeat("a", 32), strings.Repeat("b", 32)
	before := run(404, "not_found", idA)
	if err := Equal(before, run(404, "not_found", idB)); err != nil {
		t.Fatal(err)
	}
	if err := Equal(before, run(404, "hidden", idB)); err == nil {
		t.Fatal("error code change was not detected")
	}
	if err := Equal(before, run(403, "not_found", idB)); err == nil {
		t.Fatal("status change was not detected")
	}
}
