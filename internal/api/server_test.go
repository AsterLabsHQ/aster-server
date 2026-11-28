package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"gopkg.in/yaml.v3"
	contract "ones.local/backend/api"
	"ones.local/backend/internal/store"
)

const testToken = "test-only-key-not-for-deployment"

type testStore struct {
	Store
	projectPrincipal store.Principal
	created          bool
	project          string
	key              string
	input            store.CreateRecordInput
	createError      error
}

const (
	httpTestRecordID        = "01961409-0ed9-720a-902a-100000000001"
	httpTestPeerRecordID    = "01961409-0ed9-720a-902a-100000000002"
	httpTestMissingRecordID = "01961409-0ed9-720a-902a-100000000003"
	httpTestBrokenRecordID  = "01961409-0ed9-720a-902a-100000000004"
	httpTestTaskRecordID    = "01961409-0ed9-720a-902a-100000000005"
)

func (s *testStore) Projects(_ context.Context, actor store.Principal) ([]store.Project, error) {
	s.projectPrincipal = actor
	return nil, nil
}

func (s *testStore) CreateRecord(_ context.Context, _ store.Principal, project string, input store.CreateRecordInput, key string) (store.Record, error) {
	s.created, s.project, s.key, s.input = true, project, key, input
	return store.Record{ID: "record-123"}, s.createError
}

func TestProjectCredentialSelectsIdentity(t *testing.T) {
	data := &testStore{}
	server := testServer(t, data, false)
	missing := httptest.NewRecorder()
	server.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/open/v1/projects", nil))
	if missing.Code != http.StatusUnauthorized || missing.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("missing credential got %d: %s", missing.Code, missing.Body)
	}
	if data.projectPrincipal.TenantID != "" {
		t.Fatal("unauthenticated request reached storage")
	}
	req := httptest.NewRequest(http.MethodGet, "/open/v1/projects?tenantId=outside", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Tenant-ID", "outside")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("authenticated request got %d: %s", res.Code, res.Body)
	}
	if data.projectPrincipal.TenantID != "tenant" || data.projectPrincipal.MemberID != "member" || data.projectPrincipal.RequestID != res.Header().Get("X-Request-ID") {
		t.Fatalf("unexpected principal: %#v", data.projectPrincipal)
	}
	if len(data.projectPrincipal.RequestID) != 32 {
		t.Fatal("missing request ID")
	}
}

func TestWorkItemPathRequiresCanonicalUUIDv7(t *testing.T) {
	data := &applicationHTTPTestStore{}
	server := testServer(t, data, false)
	const records = "/open/v1/projects/allowed/records/"
	for _, id := range []string{
		"legacy-work-item",
		"01961409-0ed9-420a-902a-100000000001",
		"01961409-0ed9-720a-702a-100000000001",
		strings.ToUpper(httpTestRecordID),
	} {
		t.Run(id, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, records+id, nil)
			request.Header.Set("Authorization", "Bearer "+testToken)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_path"`) || data.record != "" {
				t.Fatalf("invalid identity reached the record handler: HTTP %d, %s", response.Code, response.Body)
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, records+httpTestRecordID, nil)
	request.Header.Set("Authorization", "Bearer "+testToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.project != "allowed" || data.record != httpTestRecordID {
		t.Fatalf("valid identity lost its project scope: HTTP %d, %s", response.Code, response.Body)
	}
}

func TestCreateRecordRequestValidation(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
		key         string
		status      int
	}{
		{"unknown field", "application/json", `{"typeId":"asset","title":"asset","tenantId":"other"}`, "", http.StatusBadRequest},
		{"invalid media type", "text/plain", "{}", "", http.StatusUnsupportedMediaType},
		{"null body", "application/json", "null", "", http.StatusBadRequest},
		{"null field", "application/json", `{"title":null}`, "", http.StatusBadRequest},
		{"non-UUID owner", "application/json", `{"typeId":"task","title":"Child","ownerId":"legacy-parent"}`, "", http.StatusBadRequest},
		{"case-insensitive duplicate", "application/json", `{"title":"first","Title":"second"}`, "", http.StatusBadRequest},
		{"duplicate initial link property", "application/json", `{"typeId":"asset","title":"asset","initialLinks":[{"relationId":"uses","direction":"forward","Direction":"reverse","recordId":"item"}]}`, "", http.StatusBadRequest},
		{"invalid initial link element", "application/json", `{"typeId":"asset","title":"asset","initialLinks":[null]}`, "", http.StatusBadRequest},
		{"duplicate role appearance override", "application/json", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"qa":true,"qa":false}}`, "", http.StatusBadRequest},
		{"null role appearance override", "application/json", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"qa":null}}`, "", http.StatusBadRequest},
		{"invalid role appearance identifier", "application/json", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"invalid id":true}}`, "", http.StatusBadRequest},
		{"multiple objects", "application/json", "{} {}", "", http.StatusBadRequest},
		{"large body", "application/json", `{"title":"` + strings.Repeat("a", maxRecordValueJSONBody) + `"}`, "", http.StatusRequestEntityTooLarge},
		{"invalid key", "application/json", "{}", "bad value", http.StatusBadRequest},
		{"valid", "application/json; charset=utf-8", `{"typeId":"asset","title":"asset","roleAppearanceOverrides":{"qa":true,"owner":false}}`, "my-key", http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := &testStore{}
			server := testServer(t, data, true)
			req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}
			res := httptest.NewRecorder()
			server.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			if tc.status == http.StatusCreated {
				if !data.created || data.project != "proj" || data.key != tc.key || data.input.Title != "asset" ||
					len(data.input.RoleAppearanceOverrides) != 2 || !data.input.RoleAppearanceOverrides["qa"] || data.input.RoleAppearanceOverrides["owner"] {
					t.Fatalf("unexpected storage call: %#v", data)
				}
				return
			}
			if data.created {
				t.Fatal("invalid request reached storage")
			}
			var payload errorResponse
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || payload.Code == "" || payload.RequestID != res.Header().Get("X-Request-ID") {
				t.Fatalf("invalid error response: %s", res.Body)
			}
		})
	}
}

func TestCreateRecordAcceptsFullyEscapedRichText(t *testing.T) {
	data := &testStore{}
	server := testServer(t, data, true)
	body := `{"typeId":"ticket","title":"Markdown source","values":{"description":"` + strings.Repeat(`\u0061`, 32768) + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	var description string
	if res.Code != http.StatusCreated || json.Unmarshal(data.input.Values["description"], &description) != nil ||
		len(description) != 32768 {
		t.Fatalf("escaped source did not reach record validation: %d %s", res.Code, res.Body)
	}
}

func TestConflictAndOpenAPI(t *testing.T) {
	data := &testStore{createError: &store.Error{Code: "conflict", Message: "different payload", Status: http.StatusConflict}}
	server := testServer(t, data, true)
	create := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(`{"typeId":"asset","title":"asset"}`))
	create.Header.Set("Content-Type", "application/json")
	conflict := httptest.NewRecorder()
	server.ServeHTTP(conflict, create)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict got %d: %s", conflict.Code, conflict.Body)
	}
	spec := httptest.NewRecorder()
	server.ServeHTTP(spec, httptest.NewRequest(http.MethodGet, "/open/v1/openapi.yaml", nil))
	if spec.Code != http.StatusOK || !strings.HasPrefix(spec.Header().Get("Content-Type"), "application/yaml") ||
		!strings.Contains(spec.Body.String(), "/open/v1/projects/{projectId}/records/{recordId}:") {
		t.Fatal("missing OpenAPI description")
	}
}

func TestOpenAPIMatchesRegisteredRoutes(t *testing.T) {
	var spec struct {
		OpenAPI string
		Paths   map[string]map[string]yaml.Node
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &spec); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	if !strings.HasPrefix(spec.OpenAPI, "3.1.") {
		t.Fatalf("unexpected OpenAPI version %q", spec.OpenAPI)
	}
	server := testServer(t, &testStore{}, true)
	if err := server.WalkRoute(func(route kratoshttp.RouteInfo) error {
		method := strings.ToLower(route.Method)
		if _, exists := spec.Paths[route.Path][method]; !exists {
			t.Errorf("%s %s is not documented", route.Method, route.Path)
		}
		delete(spec.Paths[route.Path], method)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for path, item := range spec.Paths {
		for key := range item {
			if key != "parameters" {
				t.Errorf("documented operation %s %s has no route", key, path)
			}
		}
	}
}

func testServer(t *testing.T, data Store, demo bool) *kratoshttp.Server {
	t.Helper()
	server := kratoshttp.NewServer()
	cfg := Config{TenantID: "tenant", MemberID: "member", Demo: demo}
	if !demo {
		cfg.BearerToken = testToken
	}
	if err := Register(server, activeFixtureMemberStore{Store: data}, cfg); err != nil {
		t.Fatal(err)
	}
	return server
}

type activeFixtureMemberStore struct{ Store }

func (activeFixtureMemberStore) ActiveTenantMember(_ context.Context, actor store.Principal) (bool, error) {
	return actor.TenantID == "tenant" && actor.MemberID == "member", nil
}
