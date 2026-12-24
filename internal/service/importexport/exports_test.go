package importexport_test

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
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/service/importexport"
)

// recordedExports remembers the last call and answers with fixed values.
type recordedExports struct{ call string }

func (r *recordedExports) CreateRecordExport(_ context.Context, actor importexportbiz.Actor, projectID string, input workitemquery.RecordExportInput) (importexportbiz.RecordExport, error) {
	r.call = strings.Join([]string{"create", actor.MemberID(), projectID, input.Format}, " ")
	return importexportbiz.RecordExport{ID: "export-1", Status: importexportbiz.RecordExportQueued}, nil
}

func (r *recordedExports) RecordExports(_ context.Context, _ importexportbiz.Actor, projectID string) (importexportbiz.RecordExportList, error) {
	r.call = "list " + projectID
	return importexportbiz.RecordExportList{Items: []importexportbiz.RecordExport{}}, nil
}

func (r *recordedExports) RecordExport(_ context.Context, _ importexportbiz.Actor, projectID, exportID string) (importexportbiz.RecordExport, error) {
	r.call = "get " + projectID + " " + exportID
	return importexportbiz.RecordExport{}, errs.New(http.StatusNotFound, "record_export_not_found", "missing")
}

func (r *recordedExports) CancelRecordExport(_ context.Context, _ importexportbiz.Actor, projectID, exportID string) (importexportbiz.RecordExport, error) {
	r.call = "cancel " + projectID + " " + exportID
	return importexportbiz.RecordExport{ID: exportID}, nil
}

func (r *recordedExports) DownloadRecordExport(_ context.Context, _ importexportbiz.Actor, projectID, exportID string) (importexportbiz.RecordExportDownload, error) {
	r.call = "download " + projectID + " " + exportID
	return importexportbiz.RecordExportDownload{FileName: "work-items.csv"}, nil
}

func TestRecordExportRoutes(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	service := new(recordedExports)
	handler := importexport.NewExportHandler(service, importexport.ExportHooks{
		ReadRequest: func(ctx kratoshttp.Context, input *workitemquery.RecordExportInput) bool {
			return json.NewDecoder(ctx.Request().Body).Decode(input) == nil
		},
		ValidIdentifier: func(id string) bool { return !strings.Contains(id, "!") },
		RequestHasBody:  func(r *http.Request) bool { return r.ContentLength != 0 },
		WriteError: func(ctx kratoshttp.Context, status int, code, _ string) error {
			return ctx.String(status, code)
		},
		HandleError: func(ctx kratoshttp.Context, _ string, err error) error {
			failure, _ := errs.As(err)
			return ctx.String(failure.Status, failure.Code)
		},
	})
	server := kratoshttp.NewServer()
	router := server.Route("/")
	for _, route := range handler.Routes() {
		if route.Entry.Credentials != authz.MemberCredentials || len(route.Entry.ApplicationScopes) != 0 {
			t.Errorf("%s %s admits other callers than members", route.Entry.Method, route.Entry.Path)
		}
		router.Handle(route.Entry.Method, route.Entry.Path, func(ctx kratoshttp.Context) error {
			return route.Handler(ctx, importexportbiz.Actor{Subject: subject, RequestID: "request"})
		})
	}
	const path = "/open/v1/projects/project/record-exports"
	for _, test := range []struct {
		method, target, body string
		status               int
		call, answer         string
	}{
		{"POST", path, `{"format":"xlsx"}`, 202, "create member project xlsx", `"status":"queued"`},
		{"GET", path, "", 200, "list project", `{"items":[]}`},
		{"GET", path + "/export", "", 404, "get project export", "record_export_not_found"},
		{"POST", path + "/export:cancel", "", 200, "cancel project export", `"id":"export"`},
		{"POST", path + "/export:download", "", 200, "download project export", `"fileName":"work-items.csv"`},
		{"POST", path + "/export:cancel", "{}", 400, "", "unexpected_body"},
		{"POST", path + "/export:download", "{}", 400, "", "unexpected_body"},
		{"GET", path + "?limit=1", "", 400, "", "invalid_query"},
		{"GET", strings.Replace(path, "/project/", "/a!/", 1), "", 400, "", "invalid_identifier"},
	} {
		service.call = ""
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(test.method, test.target, strings.NewReader(test.body)))
		if response.Code != test.status || service.call != test.call || !strings.Contains(response.Body.String(), test.answer) ||
			response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: got %d %q after %q", test.method, test.target, response.Code, response.Body, service.call)
		}
	}
}
