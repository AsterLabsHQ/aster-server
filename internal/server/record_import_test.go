package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	importexportdata "github.com/AsterLabsHQ/aster-server/internal/data/importexport"
)

type recordImportTestStore struct {
	workitemquery.Reader
	templateProject string
	templateTypeID  string
	templateFormat  string
	exported        workitemquery.RecordExportInput

	createdProject string
	createdInput   importexportbiz.CreateRecordImportInput
	createdBytes   []byte
	gotProject     string
	gotImportID    string
	mappedImportID string
	mappedInput    importexportbiz.UpdateRecordImportMappingInput
	previewedID    string
	appliedID      string
	appliedInput   importexportbiz.ApplyRecordImportInput
	canceledID     string
	errorsID       string
	errorsFormat   string
}

func (s *recordImportTestStore) RecordImportTemplate(_ context.Context, _ importexportbiz.Actor, projectID, typeID, format string) (importexportbiz.RecordImportTemplateResult, error) {
	s.templateProject, s.templateTypeID, s.templateFormat = projectID, typeID, format
	if format == "csv" {
		return importexportbiz.RecordImportTemplateResult{
			Content:     []byte("__title\n名称\n"),
			ContentType: importexportbiz.RecordImportContentTypeCSV,
			Filename:    "import-template-" + typeID + ".csv",
		}, nil
	}
	return importexportbiz.RecordImportTemplateResult{
		Content:     []byte("PK\x03\x04"),
		ContentType: importexportbiz.RecordImportContentTypeXLSX,
		Filename:    "import-template-" + typeID + ".xlsx",
	}, nil
}

func (s *recordImportTestStore) ExportRecords(_ context.Context, _ workitemquery.Caller, _ string, input workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error) {
	s.exported = input
	if input.Format == workitemquery.FormatXLSX {
		return workitemquery.RecordExportResult{
			Content:     []byte("PK\x03\x04"),
			ContentType: workitemquery.ContentTypeXLSX,
			Filename:    "work-items.xlsx",
			Count:       2,
		}, nil
	}
	return workitemquery.RecordExportResult{
		CSV:         []byte("__title\n名称\n测试\n"),
		Content:     []byte("__title\n名称\n测试\n"),
		ContentType: workitemquery.ContentTypeCSV,
		Filename:    "work-items.csv",
		Count:       1,
	}, nil
}

func (s *recordImportTestStore) CreateRecordImport(_ context.Context, _ importexportbiz.Actor, projectID string, input importexportbiz.CreateRecordImportInput) (importexportbiz.RecordImportSession, error) {
	s.createdProject = projectID
	s.createdInput = input
	if input.Content != nil {
		raw, err := io.ReadAll(input.Content)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		s.createdBytes = raw
	}
	return importexportbiz.RecordImportSession{
		ID:              httpTestRecordID,
		ProjectID:       projectID,
		TypeID:          input.TypeID,
		SourceFormat:    importexportbiz.RecordImportSourceOnes,
		FileFormat:      importexportbiz.RecordImportFormatCSV,
		FileName:        input.FileName,
		HeaderMode:      "id",
		HeaderRows:      2,
		Columns:         []importexportbiz.RecordImportColumn{{Index: 0, RawHeader: "__title", Target: "__title", Status: "matched"}},
		MappingRevision: 1,
		Status:          importexportdata.RecordImportStatusPending,
		TotalRows:       1,
	}, nil
}

func (s *recordImportTestStore) RecordImport(_ context.Context, _ importexportbiz.Actor, projectID, importID string) (importexportbiz.RecordImportSession, error) {
	s.gotProject, s.gotImportID = projectID, importID
	return importexportbiz.RecordImportSession{
		ID:              importID,
		ProjectID:       projectID,
		TypeID:          "bug",
		SourceFormat:    importexportbiz.RecordImportSourceOnes,
		FileFormat:      importexportbiz.RecordImportFormatCSV,
		FileName:        "bugs.csv",
		HeaderMode:      "id",
		HeaderRows:      2,
		Columns:         []importexportbiz.RecordImportColumn{{Index: 0, RawHeader: "__title", Target: "__title", Status: "matched"}},
		MappingRevision: 1,
		Status:          importexportdata.RecordImportStatusPending,
	}, nil
}

func (s *recordImportTestStore) UpdateRecordImportMapping(_ context.Context, _ importexportbiz.Actor, projectID, importID string, input importexportbiz.UpdateRecordImportMappingInput) (importexportbiz.RecordImportSession, error) {
	s.mappedImportID = importID
	s.mappedInput = input
	return importexportbiz.RecordImportSession{
		ID:              importID,
		ProjectID:       projectID,
		TypeID:          "bug",
		SourceFormat:    importexportbiz.RecordImportSourceOnes,
		FileFormat:      importexportbiz.RecordImportFormatCSV,
		FileName:        "bugs.csv",
		HeaderMode:      "id",
		HeaderRows:      2,
		Columns:         []importexportbiz.RecordImportColumn{{Index: 0, RawHeader: "extra", Ignored: true, Status: "ignored"}},
		MappingRevision: 2,
		Status:          importexportdata.RecordImportStatusPending,
	}, nil
}

func (s *recordImportTestStore) PreviewRecordImport(_ context.Context, _ importexportbiz.Actor, _, importID string) (importexportbiz.RecordImportPreviewResult, error) {
	s.previewedID = importID
	return importexportbiz.RecordImportPreviewResult{
		ImportID:        importID,
		ConfigRevision:  3,
		MappingRevision: 2,
		TotalRows:       1,
		CreatableRows:   1,
		ErrorRows:       0,
		Columns:         []importexportbiz.RecordImportColumn{{Index: 0, RawHeader: "__title", Target: "__title", Status: "matched"}},
		ColumnErrors:    []importexportbiz.RecordImportColumn{},
		RowErrors:       []importexportbiz.RecordImportRowError{},
		PreviewHash:     strings.Repeat("a", 64),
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
		res.Header().Get("Content-Type") != importexportbiz.RecordImportContentTypeXLSX ||
		res.Header().Get("Content-Disposition") != `attachment; filename="import-template-bug.xlsx"` ||
		data.templateProject != "proj" || data.templateTypeID != "bug" || data.templateFormat != "xlsx" {
		t.Fatalf("unexpected xlsx template response: %d headers=%v store=%+v", res.Code, res.Header(), data)
	}

	// Valid CSV template download
	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-import-template?typeId=bug&format=csv", nil)
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != importexportbiz.RecordImportContentTypeCSV {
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
		exportRes.Header().Get("Content-Type") != importexportbiz.RecordImportContentTypeXLSX ||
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

// queuedExportStore keeps the last request of a background export.
type queuedExportStore struct {
	*testStore
	importexportbiz.ExportRepo
	input *workitemquery.RecordExportInput
}

func (s *queuedExportStore) CreateRecordExport(_ context.Context, _ importexportbiz.Actor, _ string, input workitemquery.RecordExportInput) (importexportbiz.RecordExport, error) {
	s.input = &input
	return importexportbiz.RecordExport{ID: httpTestRecordID, Status: importexportbiz.RecordExportQueued}, nil
}

func TestBackgroundExportUsesTheRequestRulesOfTheDirectExport(t *testing.T) {
	store := &queuedExportStore{testStore: &testStore{}}
	server := signedInTestServer(t, store)
	for _, test := range []struct {
		contentType, body string
		status            int
	}{
		{"application/json", `{"columns":["__title"],"format":"xlsx","query":{"search":"a"}}`, http.StatusAccepted},
		{"application/json", `{"format":"xls"}`, http.StatusBadRequest},
		{"application/json", `{"format":"csv","unknown":true}`, http.StatusBadRequest},
		{"application/json", `{"recordIds":["` + httpTestRecordID + `"],"query":{}}`, http.StatusBadRequest},
		{"text/plain", `{}`, http.StatusUnsupportedMediaType},
	} {
		store.input = nil
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-exports", strings.NewReader(test.body))
		request.Header.Set("Content-Type", test.contentType)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || (store.input != nil) != (test.status == http.StatusAccepted) {
			t.Errorf("%s got %d %s", test.body, response.Code, response.Body)
		}
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-exports/not-a-uuid", nil))
	if response.Code != http.StatusBadRequest {
		t.Errorf("an invalid export ID got %d %s", response.Code, response.Body)
	}
}

func buildMultipartImportRequest(t *testing.T, fileFirst bool, typeID, fileName string, content []byte, extraFields map[string]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	writeFile := func() {
		if fileName == "" && content == nil {
			return
		}
		fw, err := mw.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	writeFields := func() {
		if typeID != "" {
			if err := mw.WriteField("typeId", typeID); err != nil {
				t.Fatal(err)
			}
		}
		for k, v := range extraFields {
			if err := mw.WriteField(k, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	if fileFirst {
		writeFile()
		writeFields()
	} else {
		writeFields()
		writeFile()
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestRecordImportSessionRoutes(t *testing.T) {
	data := &recordImportTestStore{}
	server := signedInTestServer(t, data)

	// 1. POST upload with typeId before file
	csvBody := []byte("__title\n名称\n导入测试\n")
	req := buildMultipartImportRequest(t, false, "bug", "bugs.csv", csvBody, map[string]string{"sourceFormat": "ones"})
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || data.createdProject != "proj" || data.createdInput.TypeID != "bug" ||
		data.createdInput.FileName != "bugs.csv" || !bytes.Equal(data.createdBytes, csvBody) {
		t.Fatalf("upload (typeId first) failed: %d body=%s store=%+v", res.Code, res.Body, data)
	}

	// 2. POST upload with file BEFORE typeId (multipart order independence) and mode=update
	req = buildMultipartImportRequest(t, true, "task", "tasks.csv", csvBody, map[string]string{"format": "csv", "mode": "update"})
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || data.createdInput.TypeID != "task" || data.createdInput.FileFormat != "csv" || data.createdInput.Mode != "update" {
		t.Fatalf("upload (file first, mode=update) failed: %d body=%s input=%+v", res.Code, res.Body, data.createdInput)
	}

	// Duplicate mode multipart field rejected with 400.
	var dupModeBuf bytes.Buffer
	dupMW := multipart.NewWriter(&dupModeBuf)
	if err := dupMW.WriteField("typeId", "bug"); err != nil {
		t.Fatal(err)
	}
	if err := dupMW.WriteField("mode", "create"); err != nil {
		t.Fatal(err)
	}
	if err := dupMW.WriteField("mode", "update"); err != nil {
		t.Fatal(err)
	}
	fw, err := dupMW.CreateFormFile("file", "dup.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(csvBody); err != nil {
		t.Fatal(err)
	}
	if err := dupMW.Close(); err != nil {
		t.Fatal(err)
	}
	dupReq := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports", &dupModeBuf)
	dupReq.Header.Set("Content-Type", dupMW.FormDataContentType())
	res = httptest.NewRecorder()
	server.ServeHTTP(res, dupReq)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate mode field, got %d %s", res.Code, res.Body)
	}

	// 3. POST upload validation errors: non-multipart 415, missing typeId 400, missing file 400, unknown field 400
	nonMulti := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports", strings.NewReader(`{}`))
	nonMulti.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, nonMulti)
	if res.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for json upload, got %d %s", res.Code, res.Body)
	}

	for _, bad := range []*http.Request{
		buildMultipartImportRequest(t, false, "", "bugs.csv", csvBody, nil),
		buildMultipartImportRequest(t, false, "bug", "", nil, nil),
		buildMultipartImportRequest(t, false, "bug", "bugs.csv", csvBody, map[string]string{"unknown": "1"}),
	} {
		res = httptest.NewRecorder()
		server.ServeHTTP(res, bad)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid multipart upload, got %d %s", res.Code, res.Body)
		}
	}

	// 4. GET session: valid UUIDv7 vs invalid path ID
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-imports/not-a-uuid", nil))
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_path"`) {
		t.Fatalf("expected 400 invalid_path for non-UUIDv7 importId, got %d %s", res.Code, res.Body)
	}

	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-imports/"+httpTestRecordID, nil))
	if res.Code != http.StatusOK || data.gotProject != "proj" || data.gotImportID != httpTestRecordID {
		t.Fatalf("GET record import failed: %d %s", res.Code, res.Body)
	}

	// 5. PUT mapping: valid request + strict JSON checks
	putReq := httptest.NewRequest(http.MethodPut, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+"/mapping",
		strings.NewReader(`{"expectedMappingRevision":1,"columns":[{"index":0,"ignored":true},{"index":1,"target":"severity"}]}`))
	putReq.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, putReq)
	if res.Code != http.StatusOK || data.mappedImportID != httpTestRecordID || len(data.mappedInput.Columns) != 2 ||
		!data.mappedInput.Columns[0].Ignored || data.mappedInput.Columns[1].Target != "severity" {
		t.Fatalf("PUT mapping failed: %d %s input=%+v", res.Code, res.Body, data.mappedInput)
	}

	for _, badBody := range []string{
		`{"columns":[{"index":0,"extra":true}]}`,
		`{"columns":null}`,
		`{"columns":[null]}`,
		`{"unknown":1,"columns":[]}`,
	} {
		badPut := httptest.NewRequest(http.MethodPut, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+"/mapping", strings.NewReader(badBody))
		badPut.Header.Set("Content-Type", "application/json")
		res = httptest.NewRecorder()
		server.ServeHTTP(res, badPut)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("bad mapping payload %s got %d, want 400: %s", badBody, res.Code, res.Body)
		}
	}

	// 6. POST :preview: rejects body, succeeds with empty body
	badPreview := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+":preview", strings.NewReader(`{}`))
	res = httptest.NewRecorder()
	server.ServeHTTP(res, badPreview)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"unexpected_body"`) {
		t.Fatalf("preview with body got %d %s", res.Code, res.Body)
	}

	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+":preview", nil))
	if res.Code != http.StatusOK || data.previewedID != httpTestRecordID {
		t.Fatalf("POST preview failed: %d %s", res.Code, res.Body)
	}
	var preview importexportbiz.RecordImportPreviewResult
	if err := json.Unmarshal(res.Body.Bytes(), &preview); err != nil || preview.CreatableRows != 1 || len(preview.PreviewHash) != 64 {
		t.Fatalf("unexpected preview JSON: %s %v", res.Body, err)
	}

	// 7. POST :apply: requires valid JSON + Idempotency-Key
	badApply := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+":apply",
		strings.NewReader(`{"previewHash":"`+preview.PreviewHash+`","unknown":1}`))
	badApply.Header.Set("Content-Type", "application/json")
	badApply.Header.Set("Idempotency-Key", "k1")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, badApply)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("apply with unknown field got %d %s", res.Code, res.Body)
	}

	applyReq := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+":apply",
		strings.NewReader(`{"previewHash":"`+preview.PreviewHash+`"}`))
	applyReq.Header.Set("Content-Type", "application/json")
	applyReq.Header.Set("Idempotency-Key", "import-apply-key-1")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, applyReq)
	if res.Code != http.StatusAccepted || data.appliedID != httpTestRecordID ||
		data.appliedInput.PreviewHash != preview.PreviewHash || data.appliedInput.IdempotencyKey != "import-apply-key-1" {
		t.Fatalf("POST apply failed: %d %s input=%+v", res.Code, res.Body, data.appliedInput)
	}

	// 8. POST :cancel: rejects body, succeeds with empty body
	badCancel := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+":cancel", strings.NewReader(`{}`))
	res = httptest.NewRecorder()
	server.ServeHTTP(res, badCancel)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"unexpected_body"`) {
		t.Fatalf("cancel with body got %d %s", res.Code, res.Body)
	}

	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+":cancel", nil))
	if res.Code != http.StatusOK || data.canceledID != httpTestRecordID {
		t.Fatalf("POST cancel failed: %d %s", res.Code, res.Body)
	}

	// 9. GET /errors: validates format query parameter and streams attachment
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+"/errors?format=pdf", nil))
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_import_format"`) {
		t.Fatalf("bad errors format got %d %s", res.Code, res.Body)
	}

	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj/record-imports/"+httpTestRecordID+"/errors?format=csv", nil))
	if res.Code != http.StatusOK || data.errorsID != httpTestRecordID || data.errorsFormat != "csv" ||
		!strings.Contains(res.Header().Get("Content-Type"), "text/csv") ||
		!strings.Contains(res.Header().Get("Content-Disposition"), "import-errors-") {
		t.Fatalf("GET errors csv failed: %d %v %s", res.Code, res.Header(), res.Body)
	}
}

func (s *recordImportTestStore) ApplyRecordImport(_ context.Context, _ importexportbiz.Actor, projectID, importID string, input importexportbiz.ApplyRecordImportInput) (importexportbiz.RecordImportSession, error) {
	s.appliedID, s.appliedInput = importID, input
	return importexportbiz.RecordImportSession{
		ID:        importID,
		ProjectID: projectID,
		Status:    importexportdata.RecordImportStatusPending,
	}, nil
}

func (s *recordImportTestStore) CancelRecordImport(_ context.Context, _ importexportbiz.Actor, projectID, importID string) (importexportbiz.RecordImportSession, error) {
	s.canceledID = importID
	return importexportbiz.RecordImportSession{
		ID:        importID,
		ProjectID: projectID,
		Status:    importexportdata.RecordImportStatusCanceled,
	}, nil
}

func (s *recordImportTestStore) RecordImportErrors(_ context.Context, _ importexportbiz.Actor, _, importID, format string) (importexportbiz.RecordImportTemplateResult, error) {
	s.errorsID, s.errorsFormat = importID, format
	if format == importexportbiz.RecordImportFormatCSV {
		return importexportbiz.RecordImportTemplateResult{
			Content:     []byte("__title,__import_error\n名称,错误说明\n,标题不能为空\n"),
			ContentType: importexportbiz.RecordImportContentTypeCSV,
			Filename:    "import-errors-" + importID + ".csv",
		}, nil
	}
	return importexportbiz.RecordImportTemplateResult{
		Content:     []byte("PK\x03\x04"),
		ContentType: importexportbiz.RecordImportContentTypeXLSX,
		Filename:    "import-errors-" + importID + ".xlsx",
	}, nil
}

type recordImportStep4APIStore struct {
	automationTestService
	notificationbiz.Repo
	savedRule automationmodel.AutomationRuleInput
	notiQuery notificationbiz.MemberNotificationQuery
}

func (s *recordImportStep4APIStore) PutAutomationRule(_ context.Context, _ authz.Subject, _ string, projectID, ruleID string, input automationmodel.AutomationRuleInput) (automationmodel.AutomationRule, error) {
	s.savedRule = input
	return automationmodel.AutomationRule{
		ID:             ruleID,
		ProjectID:      projectID,
		Revision:       1,
		Name:           input.Name,
		Enabled:        input.Enabled,
		Trigger:        input.Trigger,
		ConditionMatch: automationmodel.ConditionMatchAll,
		Actions:        input.Actions,
	}, nil
}

func (s *recordImportStep4APIStore) MemberNotifications(_ context.Context, _ authz.Subject, query notificationbiz.MemberNotificationQuery) (notificationbiz.MemberNotificationPage, error) {
	s.notiQuery = query
	return notificationbiz.MemberNotificationPage{
		Items: []notificationbiz.MemberNotification{
			{
				ID:        httpTestRecordID,
				Kind:      "record_import_completed",
				ProjectID: "proj",
				ImportID:  httpTestRecordID,
				Status:    importexportdata.RecordImportStatusPartiallySucceeded,
				EventType: "work_item.import_completed",
				Content: &notificationbiz.NotificationContent{
					Title:          "工作项批量导入部分成功",
					ErrorReportURL: "/open/v1/projects/proj/record-imports/" + httpTestRecordID + "/errors",
				},
			},
		},
		UnreadCount: 1,
	}, nil
}

func TestRecordImportAutomationAndNotificationAPI(t *testing.T) {
	data := &recordImportStep4APIStore{}
	server := signedInTestServer(t, data)

	// 1. Automation rule with trigger.includeImported=true allowed on work_item.created.
	goodRule := `{"name":"包含导入","installationId":"inst1","enabled":true,"trigger":{"eventType":"work_item.created","typeId":"req","includeImported":true},"actions":[{"kind":"set_fields","values":{"summary":"ok"}}]}`
	req := httptest.NewRequest(http.MethodPut, "/open/v1/projects/proj/automation-rules/r1", strings.NewReader(goodRule))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !data.savedRule.Trigger.IncludeImported {
		t.Fatalf("PUT work_item.created with includeImported=true got %d %s", res.Code, res.Body)
	}

	// 2. Automation rule with trigger.includeImported=true rejected on work_item.updated.
	badRule := `{"name":"非法配置","installationId":"inst1","enabled":true,"trigger":{"eventType":"work_item.updated","typeId":"req","includeImported":true},"actions":[{"kind":"set_fields","values":{"summary":"ok"}}]}`
	req = httptest.NewRequest(http.MethodPut, "/open/v1/projects/proj/automation-rules/r2", strings.NewReader(badRule))
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("PUT work_item.updated with includeImported=true got %d, want 400: %s", res.Code, res.Body)
	}

	// 3. Member notifications accept kind=record_import_completed and serialize importId + errorReportUrl.
	req = httptest.NewRequest(http.MethodGet, "/open/v1/me/notifications?kind=record_import_completed", nil)
	res = httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || data.notiQuery.Kind != "record_import_completed" ||
		!strings.Contains(res.Body.String(), `"importId":"`+httpTestRecordID+`"`) ||
		!strings.Contains(res.Body.String(), `"errorReportUrl":"/open/v1/projects/proj/record-imports/`+httpTestRecordID+`/errors"`) {
		t.Fatalf("GET notifications?kind=record_import_completed got %d %s", res.Code, res.Body)
	}
}
