package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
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
		if entry.Credentials&(authz.CredentialAgentRun|authz.CredentialAgentRuntime) != 0 {
			t.Errorf("unexpected agent credential on %s %s", entry.Method, entry.Path)
		}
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

func TestMemberTokenWriteFailsClosed(t *testing.T) {
	addresses, err := conf.NewTenantAddresses("single", "example.com", false)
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
