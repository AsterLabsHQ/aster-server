package workitem

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestMyWorkHandler(t *testing.T) {
	projects := &stubProjectReader{}
	srv := newTestServer(t, nil, projects, testActor(t))
	read := func(query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?"+query, nil))
		return rec
	}
	for _, query := range []string{
		"limit=0", "handlingStates=%zz", "dueDateFrom=", "dueDateTo=",
		"dueDateFrom=2027-01-01&dueDateFrom=2027-02-01", "dueDateTo=2027-01-31&dueDateTo=2027-02-28",
	} {
		if rec := read(query); rec.Code != http.StatusBadRequest || projects.lastMyWorkQuery.Limit != 0 {
			t.Fatalf("invalid my-work query %s reached reader or got %d %s", query, rec.Code, rec.Body)
		}
	}
	rec := read("limit=15&cursor=c1")
	if rec.Code != http.StatusOK || projects.lastMyWorkQuery.Limit != 15 || projects.lastMyWorkQuery.Cursor != "c1" ||
		strings.TrimSpace(rec.Body.String()) != `{"items":[]}` {
		t.Fatalf("my-work continuation got %d %s", rec.Code, rec.Body)
	}

	const revision = workitembiz.WorkItemRevision("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	projects.myWorkPage = workitembiz.MyWorkPage{
		Items: []workitembiz.MyWorkItem{{
			Record:  workitembiz.Record{Revision: 17, WorkItemRevision: revision},
			Reasons: []workitembiz.MyWorkReason{{Kind: "node", NodeID: "review", HandlingState: "waiting_for_me"}},
		}},
		Summary: &workitembiz.MyWorkSummary{WaitingForMe: 1, WaitingForOthers: 2},
	}
	rec = read("handlingStates=waiting_for_me&handlingStates=frozen&projectIds=p1&projectIds=p2" +
		"&typeIds=bug&typeIds=story&dueDateFrom=2027-01-01&dueDateTo=2027-01-31")
	want := workitembiz.MyWorkQuery{
		Limit: 50, HandlingStates: []string{"waiting_for_me", "frozen"},
		ProjectIDs: []string{"p1", "p2"}, TypeIDs: []string{"bug", "story"},
		DueDateFrom: "2027-01-01", DueDateTo: "2027-01-31",
	}
	if rec.Code != http.StatusOK || !reflect.DeepEqual(projects.lastMyWorkQuery, want) {
		t.Fatalf("my-work got %d %s query=%+v", rec.Code, rec.Body, projects.lastMyWorkQuery)
	}
	var result struct {
		Summary map[string]int `json:"summary"`
	}
	counts := map[string]int{"waitingForMe": 1, "waitingForOthers": 2, "pendingExecution": 0, "frozen": 0, "inProgress": 0}
	if json.Unmarshal(rec.Body.Bytes(), &result) != nil || !reflect.DeepEqual(result.Summary, counts) ||
		!strings.Contains(rec.Body.String(), `"handlingState":"waiting_for_me"`) ||
		!strings.Contains(rec.Body.String(), `"revision":"`+string(revision)+`"`) {
		t.Fatalf("my-work response lost handling state, counts or scoped revision: %s", rec.Body)
	}
	projects.err = errs.Invalid("invalid_cursor", "待办分页标识无效")
	if rec := read("cursor=invalid"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_cursor"`) {
		t.Fatalf("my-work cursor error got %d %s", rec.Code, rec.Body)
	}
}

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
