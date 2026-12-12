package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/agent"
	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/testworld"
)

func TestAgentTokenDeniedAtEveryNonReadMemberRoute(t *testing.T) {
	data := &resolvedSubjectHTTPStore{member: testworld.Actor{TenantID: "tenant", MemberID: "agent"}}
	server := kratoshttp.NewServer()
	check := func(_ context.Context, member authz.Subject) (bool, error) {
		if member.TenantID() != "tenant" || member.MemberID() != "agent" || member.Kind() != authz.Member {
			t.Fatalf("unexpected member lookup: %+v", member)
		}
		return false, nil
	}
	if err := registerFixture(server, Config{Identity: data, MemberTokenIsHuman: check}); err != nil {
		t.Fatal(err)
	}
	parameter := regexp.MustCompile(`\{[^}]+\}`)
	for _, entry := range AuthorizationHTTPEntries() {
		if !entry.Credentials.Allows(authz.CredentialMemberToken) || agentTokenRead(entry) {
			continue
		}
		path := parameter.ReplaceAllString(entry.Path, httpTestRecordID)
		req := httptest.NewRequest(entry.Method, path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"agent_token_read_only"`) {
			t.Errorf("%s %s: HTTP %d %s", entry.Method, entry.Path, response.Code, response.Body)
		}
	}
}

func TestAgentRuntimeEmptyPollUsesPolicy(t *testing.T) {
	s := service{agents: agent.NewService(nil).WithRuntimePolicy(agent.RuntimePolicy{PollRetrySeconds: 17})}
	server := kratoshttp.NewServer()
	server.Route("/").Handle(http.MethodPost, "/claim", func(ctx kratoshttp.Context) error {
		return s.runtimeResponse(ctx, "poll", (*agent.ClaimResult)(nil), nil)
	})
	resp := httptest.NewRecorder()
	server.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/claim", nil))
	if resp.Code != http.StatusNoContent || resp.Header().Get("Retry-After") != "17" {
		t.Fatalf("empty poll returned %d, Retry-After %q", resp.Code, resp.Header().Get("Retry-After"))
	}
}

func TestAgentRuntimeCredentialBoundaries(t *testing.T) {
	const base = "/open/v1/agent-runtime/v1"
	const attempt = base + "/projects/{projectId}/runs/{runId}/attempts/{attempt}"
	want := map[string]string{
		base + "/register": "POST", base + "/heartbeat": "POST", base + "/claim": "POST",
		attempt: "GET", attempt + "/start": "POST", attempt + "/token:rotate": "POST", attempt + "/heartbeat": "POST",
		attempt + "/activities": "POST", attempt + "/usage": "POST", attempt + "/finish": "POST", attempt + "/stopped": "POST",
	}
	runRoutes := map[string]string{
		"/open/v1/projects/{projectId}/agent-runs/{runId}/questions": "POST",
		"/mcp": "POST",
	}
	for _, entry := range AuthorizationHTTPEntries() {
		if entry.Credentials.Allows(authz.CredentialAgentRun) {
			if entry.Credentials != authz.CredentialAgentRun || runRoutes[entry.Path] != entry.Method || !allowsRunBearer(entry) {
				t.Errorf("delegation leaked to %v", entry)
			}
			delete(runRoutes, entry.Path)
			continue
		}
		if entry.Credentials&(authz.CredentialAgentRun|authz.CredentialAgentRuntime) == 0 {
			continue
		}
		if entry.Credentials != authz.CredentialAgentRuntime || want[entry.Path] != entry.Method {
			t.Errorf("unexpected agent credentials %v on %s %s", entry.Credentials.Names(), entry.Method, entry.Path)
		}
		delete(want, entry.Path)
	}
	if len(runRoutes) != 0 {
		t.Errorf("missing delegation routes: %v", runRoutes)
	}
	wantTools := map[string]bool{
		"record_read": true, "record_search": true, "comment_read": true,
		"comment_add": true, "record_patch": true, "record_transition": true, "ask_human": true,
	}
	for _, tool := range mcpTools {
		if !wantTools[tool.Name] {
			t.Errorf("unexpected delegated MCP tool %q", tool.Name)
		}
		delete(wantTools, tool.Name)
	}
	if len(wantTools) != 0 {
		t.Errorf("missing MCP tools: %v", wantTools)
	}
	if len(want) != 0 {
		t.Errorf("missing runtime-only routes: %v", want)
	}
}

func TestAgentTokenFileRoutes(t *testing.T) {
	files := &fileHTTPStore{}
	server := kratoshttp.NewServer()
	if err := registerFixture(server, Config{
		Identity:           &resolvedSubjectHTTPStore{member: testworld.Actor{TenantID: "tenant", MemberID: "agent"}},
		WorkItem:           files,
		MemberTokenIsHuman: func(context.Context, authz.Subject) (bool, error) { return false, nil },
	}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp := httptest.NewRecorder()
		server.ServeHTTP(resp, req)
		return resp
	}
	const project = "/open/v1/projects/project"
	const collection = project + "/file-uploads"
	const upload = collection + "/" + uploadHTTPID
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, collection},
		{http.MethodPost, collection + ":batch"},
		{http.MethodGet, upload},
		{http.MethodDelete, upload},
		{http.MethodPost, upload + ":sign-parts"},
		{http.MethodPost, upload + ":complete"},
	} {
		resp := call(route.method, route.path)
		if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), `"code":"agent_token_read_only"`) {
			t.Errorf("%s %s: HTTP %d %s", route.method, route.path, resp.Code, resp.Body)
		}
	}
	if files.created != 0 || files.id != "" {
		t.Fatal("agent upload request reached service")
	}
	resp := call(http.MethodGet, project+"/records/"+httpTestRecordID+"/attachments/"+uploadHTTPID)
	if resp.Code != http.StatusOK || files.recordID != httpTestRecordID || files.id != uploadHTTPID ||
		resp.Header().Get("Cache-Control") != "no-store" || !strings.Contains(resp.Body.String(), "https://files.example.test/get") {
		t.Fatalf("agent attachment download: HTTP %d %s", resp.Code, resp.Body)
	}
}

func TestAgentMCPWriteArguments(t *testing.T) {
	for _, params := range []string{
		`{"name":"comment_add","arguments":{"body":"draft","idempotencyKey":"append"}}`,
		`{"name":"record_patch","arguments":{"values":{"note":"draft","tags":["a","b"]},"workItemRevision":"r","idempotencyKey":"edit"}}`,
		`{"name":"record_transition","arguments":{"to":"pending","workItemRevision":"r","idempotencyKey":"move"}}`,
		`{"name":"record_transition","arguments":{"to":"pending","form":{"review":"ready"},"workItemRevision":"r","idempotencyKey":"move"}}`,
		`{"name":"ask_human","arguments":{"question":"ok?","idempotencyKey":"ask"}}`,
	} {
		req := mcpRequest{Params: []byte(params)}
		if _, ok := req.toolCall(); !ok {
			t.Errorf("valid input was rejected: %s", params)
		}
	}
	for _, params := range []string{
		`{"name":"comment_add","arguments":{"body":"x","idempotencyKey":"k","projectId":"other"}}`,
		`{"name":"record_patch","arguments":{"values":{"state":"x","state":"y"},"workItemRevision":"r","idempotencyKey":"k"}}`,
		`{"name":"record_transition","arguments":{"to":"x","form":{"state":{"k":1,"k":2}},"workItemRevision":"r","idempotencyKey":"k"}}`,
		`{"name":"record_transition","arguments":{"to":"x","form":{},"IdempotencyKey":"k","workItemRevision":"r"}}`,
		`{"name":"record_transition","arguments":{"to":"x","form":{},"workItemRevision":"r"}}`,
	} {
		req := mcpRequest{Params: []byte(params)}
		if _, ok := req.toolCall(); ok {
			t.Errorf("accepted invalid input: %s", params)
		}
	}
}

func TestMemberTokenWriteFailsClosed(t *testing.T) {
	addresses, err := platformconfig.NewTenantAddresses("single", "example.com", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []func(context.Context, authz.Subject) (bool, error){
		nil,
		func(context.Context, authz.Subject) (bool, error) { return true, errors.New("lookup failed") },
	} {
		server := kratoshttp.NewServer()
		if err := Register(server, Config{
			TenantAddresses: addresses, TenantLookup: fixtureTenants{single: "tenant"},
			Identity:           &resolvedSubjectHTTPStore{member: testworld.Actor{TenantID: "tenant", MemberID: "member"}},
			MemberTokenIsHuman: check,
		}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/open/v1/projects", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "lookup") {
			t.Fatalf("unavailable membership lookup: HTTP %d %s", response.Code, response.Body)
		}
	}
}

func TestAgentCredentialsCannotEnterMemberRoutes(t *testing.T) {
	server := testServer(t, &applicationHTTPTestStore{})
	for _, tokens := range [][]string{{"art1_runtime"}, {"aru1_run"}, {testToken, "aru1_run"}, {"art1_runtime", testToken}} {
		req := httptest.NewRequest(http.MethodGet, "/open/v1/projects", nil)
		for _, token := range tokens {
			req.Header.Add("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("unsupported or mixed credentials: HTTP %d %s", response.Code, response.Body)
		}
	}
}
