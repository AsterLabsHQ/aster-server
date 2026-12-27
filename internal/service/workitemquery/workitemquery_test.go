package workitemquery_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemqueryapi "github.com/AsterLabsHQ/aster-server/internal/service/workitemquery"
)

type fakeReader struct {
	queryFn   func(context.Context, workitemquery.Caller, string, workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error)
	groupFn   func(context.Context, workitemquery.Caller, string, workitemquery.RecordGroupInput) (workitemquery.RecordGroupResult, error)
	selectFn  func(context.Context, workitemquery.Caller, string, workitemquery.RecordSelectionInput) (workitemquery.RecordSelection, error)
	changesFn func(context.Context, workitemquery.Caller, string, workitemquery.RecordChangeInput) (workitemquery.RecordChangePage, error)
	crossFn   func(context.Context, workitemquery.Caller, workitemquery.CrossProjectRecordQueryInput) (workitemquery.CrossProjectRecordQueryPage, error)
	exportFn  func(context.Context, workitemquery.Caller, string, workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error)
}

func (f fakeReader) QueryRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error) {
	if f.queryFn == nil {
		return workitemquery.RecordQueryPage{}, nil
	}
	return f.queryFn(ctx, caller, projectID, input)
}

func (f fakeReader) GroupRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordGroupInput) (workitemquery.RecordGroupResult, error) {
	if f.groupFn == nil {
		return workitemquery.RecordGroupResult{}, nil
	}
	return f.groupFn(ctx, caller, projectID, input)
}

func (f fakeReader) SelectRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordSelectionInput) (workitemquery.RecordSelection, error) {
	if f.selectFn == nil {
		return workitemquery.RecordSelection{}, nil
	}
	return f.selectFn(ctx, caller, projectID, input)
}

func (f fakeReader) RecordChanges(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordChangeInput) (workitemquery.RecordChangePage, error) {
	if f.changesFn == nil {
		return workitemquery.RecordChangePage{}, nil
	}
	return f.changesFn(ctx, caller, projectID, input)
}

func (f fakeReader) QueryRecordsAcrossProjects(ctx context.Context, caller workitemquery.Caller, input workitemquery.CrossProjectRecordQueryInput) (workitemquery.CrossProjectRecordQueryPage, error) {
	if f.crossFn == nil {
		return workitemquery.CrossProjectRecordQueryPage{}, nil
	}
	return f.crossFn(ctx, caller, input)
}

func (f fakeReader) ExportRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error) {
	if f.exportFn == nil {
		return workitemquery.RecordExportResult{}, nil
	}
	return f.exportFn(ctx, caller, projectID, input)
}

func newTestServer(t *testing.T, reader workitemquery.Reader, opts ...workitemqueryapi.Option) *kratoshttp.Server {
	t.Helper()
	sub, err := authz.NewMemberSubject("tenant-1", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	caller := workitemquery.MemberCaller(sub)
	handler := workitemqueryapi.NewHandler(reader, opts...)
	srv := kratoshttp.NewServer()
	router := srv.Route("/")
	for _, route := range []workitemqueryapi.Route{
		handler.ListRecordsRoute(),
		handler.QueryRecordsRoute(),
		handler.GroupRecordsRoute(),
		handler.SelectRecordsRoute(),
		handler.ListRecordChangesRoute(),
		handler.QueryRecordsAcrossProjectsRoute(),
		handler.ExportRecordsRoute(),
	} {
		r := route
		router.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			return r.Handler(ctx, caller, "req-test")
		})
	}
	return srv
}

func TestWorkItemQueryRoutesAndValidation(t *testing.T) {
	var observed []string
	var lastProject string
	var lastQuery workitemquery.RecordQueryInput
	var lastCross workitemquery.CrossProjectRecordQueryInput
	var lastExport workitemquery.RecordExportInput

	srv := newTestServer(t, fakeReader{
		queryFn: func(_ context.Context, _ workitemquery.Caller, projectID string, input workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error) {
			lastProject = projectID
			lastQuery = input
			return workitemquery.RecordQueryPage{
				Items: []workitemquery.RecordQueryItem{{
					ID:               "01950000-0000-7000-8000-000000000001",
					TypeID:           "task",
					Title:            "Item",
					Status:           "open",
					WorkItemRevision: workitemquery.WorkItemRevision(strings.Repeat("a", 64)),
					Values:           map[string]json.RawMessage{},
					AssigneeIDs:      []string{},
				}},
				ConfigRevision: 2,
			}, nil
		},
		crossFn: func(_ context.Context, _ workitemquery.Caller, input workitemquery.CrossProjectRecordQueryInput) (workitemquery.CrossProjectRecordQueryPage, error) {
			lastCross = input
			return workitemquery.CrossProjectRecordQueryPage{
				ProjectRevisions: []workitemquery.CrossRecordProjectRevision{{ProjectID: "proj-1", ConfigRevision: 1}},
			}, nil
		},
		exportFn: func(_ context.Context, _ workitemquery.Caller, projectID string, input workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error) {
			lastProject = projectID
			lastExport = input
			return workitemquery.RecordExportResult{
				Content:     []byte("col\nval\n"),
				ContentType: workitemquery.ContentTypeCSV,
				Filename:    "work-items.csv",
				Count:       1,
			}, nil
		},
	}, workitemqueryapi.WithErrorCodeObserver(func(_ context.Context, code string) { observed = append(observed, code) }))

	// 1. GET /open/v1/projects/{projectId}/records
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/records?typeId=task&limit=25&hasNewWorkflowVersion=true", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastProject != "proj-1" || lastQuery.Limit != 25 || lastQuery.HasNewWorkflowVersion == nil || !*lastQuery.HasNewWorkflowVersion {
		t.Fatalf("list records status=%d project=%q query=%+v body=%s", rec.Code, lastProject, lastQuery, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"revision":"`+strings.Repeat("a", 64)+`"`) {
		t.Fatalf("list response missing scoped revision: %s", rec.Body.String())
	}

	// Bad limit on GET -> 400 invalid_limit.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/records?limit=500", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_limit"`) {
		t.Fatalf("bad limit status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. POST /open/v1/projects/{projectId}/records:query
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/records:query", strings.NewReader(`{"typeIds":["task"],"sort":"title_asc","limit":10}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastQuery.Sort != "title_asc" {
		t.Fatalf("query records status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Combining sort + formulaSort rejected with 400 invalid_json.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/records:query", strings.NewReader(`{"sort":"title_asc","formulaSort":{"fieldId":"f1","direction":"asc"}}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("sort+formulaSort status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. POST /open/v1/records:query
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(`{"projects":[{"projectId":"proj-1"}],"limit":20}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(lastCross.Projects) != 1 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("cross query status=%d cross=%+v body=%s", rec.Code, lastCross, rec.Body.String())
	}

	// 4. POST /open/v1/projects/{projectId}/records:export
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/records:export", strings.NewReader(`{"columns":["__title"],"format":"csv"}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastExport.Format != "csv" ||
		rec.Header().Get("X-Exported-Records") != "1" ||
		rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "work-items.csv") {
		t.Fatalf("export status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body.String())
	}

	// Error mapping & nil reader check.
	errSrv := newTestServer(t, fakeReader{
		queryFn: func(context.Context, workitemquery.Caller, string, workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error) {
			return workitemquery.RecordQueryPage{}, errs.Conflict("stale_query_cursor", "stale")
		},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/records", nil)
	errSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"stale_query_cursor"`) {
		t.Fatalf("error mapping status=%d body=%s", rec.Code, rec.Body.String())
	}

	nilSrv := newTestServer(t, nil)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/records", nil)
	nilSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil reader status=%d want 500", rec.Code)
	}
	if len(observed) == 0 {
		t.Fatal("expected error code observer to be invoked")
	}
}

func TestValidateRecordFilterJSONDynamicOperands(t *testing.T) {
	full := `{"all":[` + strings.Repeat(`{"property":"title","operator":"is_set"},`, viewsmodel.MaxRecordFilterNodes-2)
	for raw, valid := range map[string]bool{
		full + `{"property":"status","operator":"is_set"}]}`:                                                       true,
		full + `{"any":[{"property":"status","operator":"is_set"}]}]}`:                                             false,
		`{"property":"status","operator":"none_of","value":["closed"]}`:                                            true,
		`{"fieldId":"span","part":"end","operator":"lt","value":"2026-02-01"}`:                                     true,
		`{"property":null,"operator":"is_set"}`:                                                                    false,
		`{"fieldId":"owner","operator":"any_of","includeCurrentMember":true}`:                                      true,
		`{"fieldId":"owner","operator":"any_of","value":["zhou"],"includeCurrentMember":true}`:                     true,
		`{"all":[{"fieldId":"due","operator":"within","relativeDate":{"unit":"week","from":0,"to":0}}]}`:           true,
		`{"fieldId":"owner","operator":"any_of","includeCurrentMember":false}`:                                     false,
		`{"fieldId":"owner","operator":"any_of","includeCurrentMember":null}`:                                      false,
		`{"fieldId":"due","operator":"within","relativeDate":null}`:                                                false,
		`{"fieldId":"due","operator":"within","relativeDate":{"unit":"day","from":0}}`:                             false,
		`{"fieldId":"due","operator":"within","relativeDate":{"unit":"day","from":0,"to":1.5}}`:                    false,
		`{"fieldId":"due","operator":"within","relativeDate":{"unit":"day","from":0,"to":1,"zone":"UTC"}}`:         false,
		`{"any":[{"fieldId":"due","operator":"is_set"}],"relativeDate":{"unit":"day","from":0,"to":1}}`:            false,
		`{"fieldId":"due","operator":"within","relativeDate":{"unit":"day","from":0,"to":1},"currentMember":true}`: false,
	} {
		nodes := viewsmodel.MaxRecordFilterNodes
		if err := workitemqueryapi.ValidateRecordFilterJSON([]byte(raw), 1, &nodes); (err == nil) != valid {
			t.Errorf("%s: valid = %v, want %v (%v)", raw, err == nil, valid, err)
		}
	}
}

func TestValidateRecordQueryJSONFieldSorts(t *testing.T) {
	for raw, valid := range map[string]bool{
		`{"fieldSorts":[{"fieldId":"due","direction":"asc"},{"property":"title","direction":"desc"}],"includeTotal":true}`: true,
		`{"includeTotal":1}`:  false,
		`{"fieldSorts":[]}`:   false,
		`{"fieldSorts":null}`: false,
		`{"fieldSorts":{"fieldId":"due","direction":"asc"}}`:                                                          false,
		`{"fieldSorts":[{"fieldId":"due"}]}`:                                                                          false,
		`{"fieldSorts":[{"direction":"asc"}]}`:                                                                        false,
		`{"fieldSorts":[{"fieldId":"due","property":"title","direction":"asc"}]}`:                                     false,
		`{"fieldSorts":[{"fieldId":"due","direction":"asc","nulls":"first"}]}`:                                        false,
		`{"sort":"title_asc","fieldSorts":[{"property":"title","direction":"asc"}]}`:                                  false,
		`{"formulaSort":{"fieldId":"score","direction":"asc"},"fieldSorts":[{"property":"title","direction":"asc"}]}`: false,
	} {
		if err := workitemqueryapi.ValidateRecordQueryJSON([]byte(raw)); (err == nil) != valid {
			t.Errorf("%s returned %v", raw, err)
		}
	}
}

func TestValidateRecordQueryJSONWindows(t *testing.T) {
	for raw, valid := range map[string]bool{
		`{"offset":0}`: true, `{"offset":1000000,"limit":100,"unassigned":true}`: true, `{"positionOf":"item"}`: true, `{"offset":5,"positionOf":"item"}`: true,
		`{"offset":-1}`: false, `{"offset":1000001}`: false, `{"offset":null}`: false, `{"offset":"1"}`: false, `{"offset":1.5}`: false,
		`{"positionOf":""}`: false, `{"positionOf":null}`: false, `{"unassigned":false}`: false, `{"unassigned":null}`: false,
		`{"cursor":"x","offset":0}`: false, `{"cursor":"x","positionOf":"item"}`: false, `{"assigneeId":"chen","unassigned":true}`: false,
	} {
		if err := workitemqueryapi.ValidateRecordQueryJSON([]byte(raw)); (err == nil) != valid {
			t.Errorf("%s returned %v", raw, err)
		}
	}
}

func TestGroupRecordsRoute(t *testing.T) {
	var last workitemquery.RecordGroupInput
	calls := 0
	key := "open"
	srv := newTestServer(t, fakeReader{groupFn: func(_ context.Context, _ workitemquery.Caller, projectID string, input workitemquery.RecordGroupInput) (workitemquery.RecordGroupResult, error) {
		calls++
		last = input
		if projectID == "empty" {
			return workitemquery.RecordGroupResult{ConfigRevision: 1}, nil
		}
		if input.SwimlaneBy != nil {
			return workitemquery.RecordGroupResult{
				ConfigRevision: 2, Total: 1, Groups: []workitemquery.RecordGroup{{Key: &key, Count: 1}},
				Swimlanes:    []workitemquery.RecordGroup{{Count: 1}},
				Cells:        []workitemquery.RecordGroupCell{{StatusID: key, Count: 1}},
				ColumnLimits: []workitemquery.RecordColumnLimit{{StatusID: key, Limit: 1, Count: 1}},
			}, nil
		}
		return workitemquery.RecordGroupResult{ConfigRevision: 2, Total: 3, Groups: []workitemquery.RecordGroup{{Key: &key, Count: 2}, {Count: 1}}}, nil
	}})
	post := func(project, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project+"/records:group", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		srv.ServeHTTP(response, request)
		return response
	}
	response := post("proj-1", `{"query":{"typeIds":["bug"],"unassigned":true},"groupBy":{"property":"status"}}`)
	if want := `{"configRevision":2,"total":3,"unreadable":0,"groups":[{"key":"open","count":2},{"count":1}]}`; response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != want || last.GroupBy.Property != "status" || last.Query == nil || !last.Query.Unassigned {
		t.Fatalf("group returned %d %s for %+v", response.Code, response.Body, last)
	}
	if response = post("proj-1", `{"groupBy":{"fieldId":"tags"},"search":"api","limit":20}`); response.Code != http.StatusOK || last.Search != "api" || last.Limit != 20 {
		t.Fatalf("group search returned %d %s for %+v", response.Code, response.Body, last)
	}
	if response = post("empty", `{"groupBy":{"fieldId":"priority"}}`); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"groups":[]`) {
		t.Fatalf("empty groups returned %d %s", response.Code, response.Body)
	}
	response = post("proj-1", `{"query":{"viewId":"board","quickFilterIds":["urgent"]},"groupBy":{"property":"status"},"swimlaneBy":{"property":"assignee"}}`)
	if want := `"swimlanes":[{"count":1}],"cells":[{"statusId":"open","count":1}],"columnLimits":[{"statusId":"open","limit":1,"count":1,"overLimit":false}]`; response.Code != http.StatusOK ||
		last.SwimlaneBy == nil || last.SwimlaneBy.Property != "assignee" || last.Query == nil || last.Query.ViewID != "board" ||
		len(last.Query.QuickFilterIDs) != 1 || last.Query.QuickFilterIDs[0] != "urgent" || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("board returned %d %s for %+v", response.Code, response.Body, last)
	}
	response = post("proj-1", `{"groupBy":{"property":"status"},"swimlaneBy":{"property":"assignee"},"fieldIds":[],"windows":[{"statusId":"open","limit":1},{"statusId":"open","laneKey":"me","offset":3,"limit":2}]}`)
	if response.Code != http.StatusOK || last.FieldIDs == nil || len(*last.FieldIDs) != 0 || len(last.Windows) != 2 ||
		last.Windows[0].LaneKey != nil || last.Windows[1].LaneKey == nil || *last.Windows[1].LaneKey != "me" || last.Windows[1].Offset != 3 {
		t.Fatalf("windows returned %d %s for %+v", response.Code, response.Body, last)
	}
	calls = 0
	for _, invalid := range []string{
		`"fieldIds":[]`, `"windows":[]`, `"windows":[{}]`, `"windows":[{"statusId":"a","limit":51}]`,
		`"search":"","windows":[{"statusId":"a","limit":1}]`,
		`"windows":[{"statusId":"a","laneKey":"m","limit":1}]`,
		`"windows":[{"statusId":"a","limit":1},{"statusId":"a","limit":1,"offset":1}]`,
	} {
		response = post("proj-1", `{"groupBy":{"property":"status"},`+invalid+`}`)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_record_group") || calls != 0 {
			t.Errorf("%s returned %d %s after %d calls", invalid, response.Code, response.Body, calls)
		}
	}
	for _, body := range []string{
		`{}`, `[]`, `{"groupBy":null}`, `{"groupBy":{}}`, `{"groupBy":{"property":"status","fieldId":"priority"}}`, `{"groupBy":{"name":"status"}}`,
		`{"groupBy":{"property":"status"},"windows":null}`, `{"groupBy":{"property":"status"},"windows":[null]}`,
		`{"groupBy":{"property":"status"},"windows":[{"statusId":"open","limit":1,"offset":null}]}`,
		`{"groupBy":{"property":"status"},"windows":[{"statusId":"open","limit":1,"cursor":"x"}]}`,
		`{"groupBy":{"property":"status"},"windows":[{"statusId":"open","limit":1,"limit":2}]}`,
		`{"groupBy":{"property":"status"},"windows":[{"statusId":"open","limit":1}],"fieldIds":null}`,
		`{"groupBy":{"property":"status"},"swimlaneBy":null}`, `{"groupBy":{"property":"status"},"swimlaneBy":{}}`,
		`{"groupBy":{"property":"status"},"swimlaneBy":{"property":"assignee","fieldId":"priority"}}`,
		`{"groupBy":{"property":"status"},"swimlaneBy":{"fieldId":"one","fieldId":"two"}}`,
		`{"groupBy":{"property":"status"},"swimlaneBy":{"FieldId":"priority"}}`, `{"groupBy":{"property":"status"},"swimlaneBy":{"fieldId":null}}`,
		`{"groupBy":{"property":"status"},"query":null}`, `{"groupBy":{"property":"status"},"extra":1}`,
		`{"groupBy":{"property":"status"},"limit":0}`, `{"groupBy":{"property":"status"},"limit":1001}`, `{"groupBy":{"property":"status"},"limit":null}`,
		`{"groupBy":{"fieldId":"tags"},"search":null}`, `{"groupBy":{"fieldId":"tags"},"search":7}`, `{"groupBy":{"fieldId":"tags"},"search":"` + strings.Repeat("x", 201) + `"}`,
		`{"groupBy":{"property":"status"},"query":{"cursor":"x"}}`, `{"groupBy":{"property":"status"},"query":{"limit":5}}`,
		`{"groupBy":{"property":"status"},"query":{"offset":0}}`, `{"groupBy":{"property":"status"},"query":{"positionOf":"item"}}`,
		`{"groupBy":{"property":"status"},"query":{"includeTotal":true}}`, `{"groupBy":{"property":"status"},"query":{"fieldIds":[]}}`,
	} {
		if response := post("proj-1", body); response.Code != http.StatusBadRequest || calls != 0 {
			t.Errorf("%s returned %d after %d calls", body, response.Code, calls)
		}
	}
}

func TestListRecordChangesRoute(t *testing.T) {
	var last workitemquery.RecordChangeInput
	calls := 0
	srv := newTestServer(t, fakeReader{changesFn: func(_ context.Context, _ workitemquery.Caller, _ string, input workitemquery.RecordChangeInput) (workitemquery.RecordChangePage, error) {
		calls++
		last = input
		return workitemquery.RecordChangePage{Cursor: "next", ConfigRevision: 3, Items: []workitemquery.RecordSelectionItem{}, UnavailableIDs: []string{"gone"}}, nil
	}})
	post := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/records:changes", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		srv.ServeHTTP(response, request)
		return response
	}
	response := post(`{"cursor":"now","recordIds":["gone"]}`)
	if want := `{"cursor":"next","hasMore":false,"configRevision":3,"items":[],"unavailableIds":["gone"]}`; response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != want || last.Cursor != "now" || len(last.RecordIDs) != 1 {
		t.Fatalf("changes returned %d %s for %+v", response.Code, response.Body, last)
	}
	calls = 0
	for _, body := range []string{`[]`, `{"cursor":null}`, `{"cursor":""}`, `{"cursor":1}`, `{"recordIds":null}`, `{"recordIds":"one"}`, `{"since":"now"}`} {
		if response := post(body); response.Code != http.StatusBadRequest || calls != 0 {
			t.Errorf("%s returned %d after %d calls", body, response.Code, calls)
		}
	}
}

func TestSelectRecordsRoute(t *testing.T) {
	var last workitemquery.RecordSelectionInput
	calls := 0
	srv := newTestServer(t, fakeReader{selectFn: func(_ context.Context, _ workitemquery.Caller, projectID string, input workitemquery.RecordSelectionInput) (workitemquery.RecordSelection, error) {
		calls++
		last = input
		if projectID == "empty" {
			return workitemquery.RecordSelection{ConfigRevision: 1}, nil
		}
		return workitemquery.RecordSelection{ConfigRevision: 2, Total: 9, Items: []workitemquery.RecordSelectionItem{{ID: "one", WorkItemRevision: "r"}}}, nil
	}})
	post := func(project, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project+"/records:select", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		srv.ServeHTTP(response, request)
		return response
	}
	response := post("proj-1", `{"query":{"typeIds":["bug"]},"offset":4,"limit":5000}`)
	if want := `{"configRevision":2,"total":9,"items":[{"id":"one","revision":"r"}]}`; response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != want || last.Offset != 4 || last.Limit != 5000 || last.Query == nil {
		t.Fatalf("select returned %d %s for %+v", response.Code, response.Body, last)
	}
	if response = post("empty", `{}`); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"items":[]`) || last.Query != nil {
		t.Fatalf("an empty selection returned %d %s", response.Code, response.Body)
	}
	calls = 0
	for _, body := range []string{
		`[]`, `{"limit":0}`, `{"limit":5001}`, `{"limit":null}`, `{"offset":-1}`, `{"offset":"1"}`, `{"query":null}`, `{"query":{"limit":5}}`, `{"query":{"cursor":"x"}}`, `{"ids":[]}`,
	} {
		if response := post("proj-1", body); response.Code != http.StatusBadRequest || calls != 0 {
			t.Errorf("%s returned %d after %d calls", body, response.Code, calls)
		}
	}
}

func TestValidateQuickFilterIDsJSON(t *testing.T) {
	for raw, valid := range map[string]bool{
		`{"viewId":"v1","quickFilterIds":["qf1","qf2"]}`:                                 true,
		`{"viewId":"v1","quickFilterIds":[]}`:                                            true,
		`{"viewId":"v1","quickFilterIds":null}`:                                          false,
		`{"viewId":"v1","quickFilterIds":["qf1","qf1"]}`:                                 false,
		`{"viewId":"v1","quickFilterIds":["bad id"]}`:                                    false,
		`{"viewId":"v1","quickFilterIds":["a","b","c","d","e","f","g","h","i","j","k"]}`: false,
	} {
		if err := workitemqueryapi.ValidateRecordQueryJSON([]byte(raw)); (err == nil) != valid {
			t.Errorf("ValidateRecordQueryJSON(%s) = %v, want valid=%v", raw, err, valid)
		}
		exportRaw := `{"format":"csv","columns":["__title"],"query":` + raw + `}`
		if err := workitemqueryapi.ValidateRecordExportJSON([]byte(exportRaw)); (err == nil) != valid {
			t.Errorf("ValidateRecordExportJSON(%s) = %v, want valid=%v", exportRaw, err, valid)
		}
	}
}
