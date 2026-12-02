package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type recordImportTestStore struct {
	Store
	templateProject string
	templateTypeID  string
	templateFormat  string
	exported        store.RecordExportInput
}

func (s *recordImportTestStore) RecordImportTemplate(_ context.Context, _ store.Principal, projectID, typeID, format string) (store.RecordImportTemplateResult, error) {
	s.templateProject, s.templateTypeID, s.templateFormat = projectID, typeID, format
	if format == "csv" {
		return store.RecordImportTemplateResult{
			Content:     []byte("__title\n名称\n"),
			ContentType: store.RecordImportContentTypeCSV,
			Filename:    "import-template-" + typeID + ".csv",
		}, nil
	}
	return store.RecordImportTemplateResult{
		Content:     []byte("PK\x03\x04"),
		ContentType: store.RecordImportContentTypeXLSX,
		Filename:    "import-template-" + typeID + ".xlsx",
	}, nil
}

func (s *recordImportTestStore) ExportRecords(_ context.Context, _ store.Principal, _ string, input store.RecordExportInput) (store.RecordExportResult, error) {
	s.exported = input
	if input.Format == store.RecordImportFormatXLSX {
		return store.RecordExportResult{
			Content:     []byte("PK\x03\x04"),
			ContentType: store.RecordImportContentTypeXLSX,
			Filename:    "work-items.xlsx",
			Count:       2,
		}, nil
	}
	return store.RecordExportResult{
		CSV:         []byte("__title\n名称\n测试\n"),
		Content:     []byte("__title\n名称\n测试\n"),
		ContentType: store.RecordImportContentTypeCSV,
		Filename:    "work-items.csv",
		Count:       1,
	}, nil
}

func TestRecordImportTemplateAndAlignedExportRoutes(t *testing.T) {
	data := &recordImportTestStore{}
	server := signedInTestServer(t, data)

	// Valid XLSX template download
	req := httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-import-template?typeId=bug&format=xlsx", nil)
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK ||
		res.Header().Get("Content-Type") != store.RecordImportContentTypeXLSX ||
		res.Header().Get("Content-Disposition") != `attachment; filename="import-template-bug.xlsx"` ||
		data.templateProject != "proj" || data.templateTypeID != "bug" || data.templateFormat != "xlsx" {
		t.Fatalf("unexpected xlsx template response: %d headers=%v store=%+v", res.Code, res.Header(), data)
	}

	// Valid CSV template download
	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-import-template?typeId=bug&format=csv", nil)
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != store.RecordImportContentTypeCSV {
		t.Fatalf("unexpected csv template response: %d %s", res.Code, res.Body)
	}

	// Missing typeId / bad format / unknown param rejected
	for _, query := range []string{
		"",
		"?typeId=bad%20id",
		"?typeId=bug&format=pdf",
		"?typeId=bug&extra=1",
		"?typeId=bug&typeId=task",
	} {
		req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-import-template"+query, nil)
		res = httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("query %q got %d, want 400: %s", query, res.Code, res.Body)
		}
	}

	// Export with format=xlsx and importable=true
	exportReq := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records:export",
		strings.NewReader(`{"columns":["__title","__parent"],"format":"xlsx","importable":true}`))
	exportReq.Header.Set("Content-Type", "application/json")
	exportRes := httptest.NewRecorder()
	server.ServeHTTP(exportRes, exportReq)
	if exportRes.Code != http.StatusOK ||
		exportRes.Header().Get("Content-Type") != store.RecordImportContentTypeXLSX ||
		exportRes.Header().Get("Content-Disposition") != `attachment; filename="work-items.xlsx"` ||
		exportRes.Header().Get("X-Exported-Records") != "2" ||
		data.exported.Format != "xlsx" || !data.exported.Importable {
		t.Fatalf("unexpected xlsx export response: %d headers=%v input=%+v", exportRes.Code, exportRes.Header(), data.exported)
	}

	// Invalid export format rejected
	badExport := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records:export",
		strings.NewReader(`{"format":"xls"}`))
	badExport.Header.Set("Content-Type", "application/json")
	badRes := httptest.NewRecorder()
	server.ServeHTTP(badRes, badExport)
	if badRes.Code != http.StatusBadRequest {
		t.Fatalf("invalid format got %d, want 400: %s", badRes.Code, badRes.Body)
	}
}
