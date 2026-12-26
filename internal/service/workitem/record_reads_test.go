package workitem

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestQueryRecordHistoryHandler(t *testing.T) {
	actor := testActor(t)
	const recID = "01961409-0ed9-720a-902a-100000000001"
	projects := &stubProjectReader{
		historyQueryPage: workitemquery.RecordHistoryQueryPage{
			Items: []workitemquery.RecordHistoryQueryEntry{{
				RecordHistoryEntry: workitembiz.RecordHistoryEntry{ID: "ev-1", Type: "work_item.created", Data: json.RawMessage(`{}`)},
				RecordID:           recID,
			}},
		},
	}
	h := NewHandler(nil, nil, nil, nil, projects, testObjectMemberHooks())
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records:query-history", func(ctx kratoshttp.Context) error {
		return h.QueryRecordHistory(ctx, actor)
	})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records:query-history",
		strings.NewReader(`{"recordIds":["`+recID+`"],"memberIds":["zhou"],"eventTypes":["work_item.created"],"from":"2026-01-01T00:00:00Z","to":"2026-06-01T00:00:00Z","limit":20}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recordId":"`+recID+`"`) ||
		projects.lastProjectID != "p1" || projects.lastHistoryQueryInput.Limit != 20 {
		t.Fatalf("valid query-history got %d %s input=%+v", rec.Code, rec.Body.String(), projects.lastHistoryQueryInput)
	}
	for _, body := range []string{
		`{"recordIds":[]}`,
		`{"recordIds":["not-a-uuid"]}`,
		`{"recordIds":["` + recID + `","` + recID + `"]}`,
		`{"memberIds":[]}`,
		`{"eventTypes":[]}`,
		`{"from":"2026-01-01"}`,
		`{"from":"2026-06-01T00:00:00Z","to":"2026-01-01T00:00:00Z"}`,
		`{"from":"2025-01-01T00:00:00Z","to":"2026-06-01T00:00:00Z"}`,
		`{"limit":0}`,
		`{"limit":101}`,
		`{"unknown":1}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records:query-history", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid query-history %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
