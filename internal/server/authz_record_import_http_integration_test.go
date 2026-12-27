package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	importexportdata "github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type authzImportRequest struct {
	method, path, contentType, idempotencyKey string
	body                                      []byte
}

func (input authzImportRequest) query(h configurationHTTP, authorization string) testworld.Query {
	return testworld.Query{Fetch: func(string) (testworld.Response, error) {
		req, err := http.NewRequestWithContext(h.ctx, input.method, h.server.URL+input.path, bytes.NewReader(input.body))
		if err != nil {
			return testworld.Response{}, err
		}
		req.Header.Set("Authorization", authorization)
		if input.contentType != "" {
			req.Header.Set("Content-Type", input.contentType)
		}
		if input.idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", input.idempotencyKey)
		}
		response, err := h.server.Client().Do(req)
		if err != nil {
			return testworld.Response{}, err
		}
		defer response.Body.Close()
		const limit = 2 << 20
		body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
		if err == nil && len(body) > limit {
			err = fmt.Errorf("import test response exceeds %d bytes", limit)
		}
		return testworld.Response{Status: response.StatusCode, ContentType: response.Header.Get("Content-Type"), Body: body}, err
	}}
}

func authzImportJSON(t *testing.T, method, path, key string, value any) authzImportRequest {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return authzImportRequest{method: method, path: path, contentType: "application/json", idempotencyKey: key, body: body}
}

func authzImportUpload(t *testing.T, path, typeID, input string) authzImportRequest {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("typeId", typeID); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "work-items.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, input); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return authzImportRequest{method: http.MethodPost, path: path, contentType: writer.FormDataContentType(), body: body.Bytes()}
}

func authzImportDecode[T any](t *testing.T, query testworld.Query, status int) T {
	t.Helper()
	response := captureAuthzWorld(t, "record import", query, status, 1)[0]
	var result T
	if err := json.Unmarshal(response.Body, &result); err != nil {
		t.Fatalf("decode record import response: %v", err)
	}
	return result
}

func authzImportProblem(t *testing.T, query testworld.Query, status int, code string) []testworld.Response {
	t.Helper()
	pages := captureAuthzWorld(t, "record import denial", query, status, 1)
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(pages[0].Body, &problem); err != nil || problem.Code != code {
		t.Fatalf("import denial = %q (%v), want %q", pages[0].Body, err, code)
	}
	return pages
}

func authzImportSessionRequests(t *testing.T, path, previewHash string) []struct {
	name    string
	request authzImportRequest
} {
	t.Helper()
	return []struct {
		name    string
		request authzImportRequest
	}{
		{"status", authzImportRequest{method: http.MethodGet, path: path}},
		{"mapping", authzImportJSON(t, http.MethodPut, path+"/mapping", "", importexportbiz.UpdateRecordImportMappingInput{
			Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 1, Target: "state-world"}},
		})},
		{"preview", authzImportRequest{method: http.MethodPost, path: path + ":preview"}},
		{"apply", authzImportJSON(t, http.MethodPost, path+":apply", "record-import-authorization", importexportbiz.ApplyRecordImportInput{PreviewHash: previewHash})},
		{"cancel", authzImportRequest{method: http.MethodPost, path: path + ":cancel"}},
		{"errors", authzImportRequest{method: http.MethodGet, path: path + "/errors?format=csv"}},
	}
}

const authzImportInputCSV = "__title,state-world\n名称,交付状态\n导入的共同工作项,done-world\n"

func TestAuthorizationImportSessionHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	path := "/open/v1/projects/" + world.project.ID + "/record-imports"
	upload := authzImportUpload(t, path, "ticket-world", authzImportInputCSV)
	hidden := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(world.http, world.owner), http.StatusCreated)
	itemPath := path + "/" + hidden.ID
	preview := authzImportDecode[importexportbiz.RecordImportPreviewResult](t,
		(authzImportRequest{method: http.MethodPost, path: itemPath + ":preview"}).query(world.http, world.owner), http.StatusOK)
	if preview.CreatableRows != 1 || len(preview.PreviewHash) != 64 {
		t.Fatalf("owner must have one valid row before the isolation probes: %+v", preview)
	}
	cases := authzImportSessionRequests(t, itemPath, preview.PreviewHash)
	nonowner := make([][]testworld.Response, len(cases))
	for i, test := range cases {
		nonowner[i] = authzImportProblem(t, test.request.query(world.http, world.reader), http.StatusNotFound, "record_import_not_found")
	}
	ownerRead := authzImportDecode[importexportbiz.RecordImportSession](t, world.get(world.owner, itemPath), http.StatusOK)
	if ownerRead.ID != hidden.ID || ownerRead.Status != importexportdata.RecordImportStatusPending || ownerRead.PreviewHash != preview.PreviewHash {
		t.Fatalf("nonowner operations changed the retained upload: %+v", ownerRead)
	}

	// Only the other member's session changes. Probe the identical URL and
	// payload even for the apply command, using the owner's valid preview hash.
	remove := authzWorldResult(world.db.ExecContext(world.ctx, "DELETE FROM record_import_sessions WHERE (tenant_id,project_id,id)=($1,$2,$3)",
		world.admin.TenantID, world.project.ID, hidden.ID)).require(t)
	if n := authzWorldResult(remove.RowsAffected()).require(t); n != 1 {
		t.Fatalf("removed %d hidden import sessions, want one", n)
	}
	for i, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			absent := authzImportProblem(t, test.request.query(world.http, world.reader), http.StatusNotFound, "record_import_not_found")
			if err := testworld.Equal(nonowner[i], absent); err != nil {
				t.Fatal(err)
			}
		})
	}

	// The direct administrator can inspect and cancel another member's
	// import, while the preparatory and submission operations stay owner-only.
	editorSession := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(world.http, world.reader), http.StatusCreated)
	editorPath := path + "/" + editorSession.ID
	editorPreview := authzImportDecode[importexportbiz.RecordImportPreviewResult](t,
		(authzImportRequest{method: http.MethodPost, path: editorPath + ":preview"}).query(world.http, world.reader), http.StatusOK)
	if editorPreview.CreatableRows != 1 || len(editorPreview.PreviewHash) != 64 {
		t.Fatalf("editor must have one valid row: %+v", editorPreview)
	}
	for _, test := range authzImportSessionRequests(t, editorPath, editorPreview.PreviewHash) {
		switch test.name {
		case "status", "errors":
			captureAuthzWorld(t, test.name, test.request.query(world.http, world.owner), http.StatusOK, 1)
		case "mapping", "preview", "apply":
			authzImportProblem(t, test.request.query(world.http, world.owner), http.StatusNotFound, "record_import_not_found")
		case "cancel":
			canceled := authzImportDecode[importexportbiz.RecordImportSession](t, test.request.query(world.http, world.owner), http.StatusOK)
			if canceled.Status != importexportdata.RecordImportStatusCanceled {
				t.Fatalf("administrator could not cancel a pending import: %+v", canceled)
			}
		}
	}
}

func TestAuthorizationImportInstallationWriteScopeHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	h := world.http
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	app := configurationHTTPDecode[openplatformbiz.Application](h, http.MethodPost, "/open/v1/applications", world.owner,
		openplatformbiz.CreateApplicationInput{Name: "导入权限验收", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	installation := configurationHTTPDecode[openplatformbiz.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", world.owner,
		openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}, http.StatusCreated)
	h.request(http.MethodPut, "/open/v1/application-installations/"+installation.Installation.ID+"/projects/"+world.project.ID,
		world.owner, map[string]any{"role": "editor", "automationAssign": false}, http.StatusOK)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(installation.ClientID+":"+installation.ClientSecret))
	bearer := func(scope string) string {
		t.Helper()
		token := configurationHTTPDecode[openplatformbiz.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basic,
			url.Values{"grant_type": {"client_credentials"}, "scope": {scope}}, http.StatusOK)
		if token.AccessToken == "" || token.Scope != scope {
			t.Fatal("token did not retain its single requested scope")
		}
		return "Bearer " + token.AccessToken
	}
	reader, writer := bearer(openplatformbiz.ApplicationScopeWorkItemsRead), bearer(openplatformbiz.ApplicationScopeWorkItemsWrite)

	projectPath := "/open/v1/projects/" + world.project.ID
	template := authzImportRequest{method: http.MethodGet, path: projectPath + "/record-import-template?typeId=ticket-world&format=csv"}
	upload := authzImportUpload(t, projectPath+"/record-imports", "ticket-world", authzImportInputCSV)
	authzImportProblem(t, template.query(h, reader), http.StatusForbidden, "insufficient_scope")
	authzImportProblem(t, upload.query(h, reader), http.StatusForbidden, "insufficient_scope")
	sheet := captureAuthzWorld(t, "writer template", template.query(h, writer), http.StatusOK, 1)[0]
	rows, err := csv.NewReader(strings.NewReader(string(sheet.Body))).ReadAll()
	if err != nil || len(rows) < 2 || !strings.Contains(strings.Join(rows[0], ","), "state-world") {
		t.Fatalf("writer template missing its writable field: %v, %v", rows, err)
	}
	session := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(h, writer), http.StatusCreated)
	itemPath := projectPath + "/record-imports/" + session.ID
	preview := authzImportDecode[importexportbiz.RecordImportPreviewResult](t,
		(authzImportRequest{method: http.MethodPost, path: itemPath + ":preview"}).query(h, writer), http.StatusOK)
	if preview.CreatableRows != 1 || len(preview.PreviewHash) != 64 {
		t.Fatalf("write-scope preview must authorize one row: %+v", preview)
	}
	for _, test := range authzImportSessionRequests(t, itemPath, preview.PreviewHash) {
		t.Run(test.name, func(t *testing.T) {
			authzImportProblem(t, test.request.query(h, reader), http.StatusForbidden, "insufficient_scope")
		})
	}
	readback := authzImportDecode[importexportbiz.RecordImportSession](t, world.get(writer, itemPath), http.StatusOK)
	if readback.ID != session.ID || readback.PreviewHash != preview.PreviewHash {
		t.Fatalf("write-only token did not read its own session: %+v", readback)
	}
	apply := authzImportJSON(t, http.MethodPost, itemPath+":apply", "write-only-import", importexportbiz.ApplyRecordImportInput{PreviewHash: preview.PreviewHash})
	queued := authzImportDecode[importexportbiz.RecordImportSession](t, apply.query(h, writer), http.StatusAccepted)
	if queued.QueuedAt == nil {
		t.Fatal("application import was not queued")
	}
}
