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
	workitemqueryapi "github.com/AsterLabsHQ/aster-server/internal/service/workitemquery"
)

type fakeReader struct {
	queryFn  func(context.Context, workitemquery.Caller, string, workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error)
	crossFn  func(context.Context, workitemquery.Caller, workitemquery.CrossProjectRecordQueryInput) (workitemquery.CrossProjectRecordQueryPage, error)
	exportFn func(context.Context, workitemquery.Caller, string, workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error)
}

func (f fakeReader) QueryRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordQueryInput) (workitemquery.RecordQueryPage, error) {
	if f.queryFn == nil {
		return workitemquery.RecordQueryPage{}, nil
	}
	return f.queryFn(ctx, caller, projectID, input)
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
	for raw, valid := range map[string]bool{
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
		nodes := 32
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
