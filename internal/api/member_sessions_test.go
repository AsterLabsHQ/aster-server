package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/domain/definition"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
)

const testMemberToken = "ones_member_fixture_only"

type memberSessionTestStore struct {
	identityapi.Service
	definitionTestService
	revoked bool
	created definition.Actor
	info    domainidentity.MemberSession
}

func (*memberSessionTestStore) ActiveTenantMember(context.Context, testworld.Actor) (bool, error) {
	return false, nil
}

func (*memberSessionTestStore) ResolveMemberAccessToken(context.Context, string, string) (authz.Subject, error) {
	return authz.Subject{}, errs.Unauthorized("invalid_member_access_token", "invalid member access token")
}

func (s *memberSessionTestStore) PasswordLogin(_ context.Context, tenant string, input domainidentity.PasswordLoginInput) (domainidentity.MemberSessionCredential, error) {
	if tenant != s.info.TenantID || input.Login != "test-login" || input.Password != "fixture-password" {
		return domainidentity.MemberSessionCredential{}, errs.Unauthorized("invalid_login_credentials", "invalid credentials")
	}
	return domainidentity.MemberSessionCredential{Token: testMemberToken, MemberSession: s.info}, nil
}

func (s *memberSessionTestStore) ResolveMemberSession(_ context.Context, tenant, token string) (domainidentity.MemberSession, error) {
	if token != testMemberToken || tenant != s.info.TenantID || s.revoked {
		return domainidentity.MemberSession{}, errs.Unauthorized("invalid_member_session", "invalid session")
	}
	return s.info, nil
}

func (s *memberSessionTestStore) RevokeMemberSession(_ context.Context, tenant, token string) error {
	if token != testMemberToken || tenant != s.info.TenantID {
		return errors.New("unexpected session to revoke")
	}
	s.revoked = true
	return nil
}

func (s *memberSessionTestStore) CreateSpace(_ context.Context, actor definition.Actor, name string) (definition.Space, error) {
	s.created = actor
	return definition.Space{ID: "result", Name: name}, nil
}

func TestMemberLoginBindsBrowserTenantAndMutation(t *testing.T) {
	data := &memberSessionTestStore{info: domainidentity.MemberSession{TenantID: "real-tenant", MemberID: "real-member", Name: "Fixture", ExpiresAt: time.Now().Add(time.Hour)}}
	server := kratoshttp.NewServer()
	if err := registerFixture(server, Config{Identity: data, TenantLookup: fixtureTenants{single: data.info.TenantID}, Definition: data}); err != nil {
		t.Fatal(err)
	}
	post := httptest.NewRequest(http.MethodPost, "/open/v1/auth/session", strings.NewReader(`{"login":"test-login","password":"fixture-password"}`))
	post.Header.Set("Content-Type", "application/json")
	reply := httptest.NewRecorder()
	server.ServeHTTP(reply, post)
	if len(reply.Result().Cookies()) != 1 {
		t.Fatalf("organization password login must set only the member cookie: %d %s", reply.Code, reply.Body)
	}
	var sessionCookie *http.Cookie
	for _, cookie := range reply.Result().Cookies() {
		if cookie.Name == "__Host-ones_session" {
			sessionCookie = cookie
		}
	}
	if reply.Code != http.StatusNoContent || sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure ||
		sessionCookie.SameSite != http.SameSiteLaxMode || reply.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unexpected password login %d", reply.Code)
	}
	state := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/open/v1/auth/session", nil)
	request.AddCookie(sessionCookie)
	server.ServeHTTP(state, request)
	var info struct {
		domainidentity.MemberSession
		CSRFToken string `json:"csrfToken"`
	}
	if state.Code != http.StatusOK || json.Unmarshal(state.Body.Bytes(), &info) != nil || info.TenantID != data.info.TenantID ||
		info.CSRFToken == "" || strings.Contains(state.Body.String(), testMemberToken) {
		t.Fatalf("unexpected member session response %d", state.Code)
	}
	for _, tc := range []struct {
		method, path, body, csrf, authorization string
		status                                  int
	}{
		{http.MethodPost, "/open/v1/spaces", `{"name":"My space"}`, "", "", 403},
		{http.MethodPost, "/open/v1/spaces", `{"name":"My space"}`, info.CSRFToken, "Bearer invalid", 401},
		{http.MethodPost, "/open/v1/spaces", `{"name":"My space"}`, info.CSRFToken, "", 201},
		{http.MethodDelete, "/open/v1/auth/session", "", "wrong", "", 403},
		{http.MethodDelete, "/open/v1/auth/session", "", info.CSRFToken, "", 204},
		{http.MethodGet, "/open/v1/auth/session", "", "", "", 401},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.AddCookie(sessionCookie)
		request.Header.Set("X-Tenant-ID", "different-tenant")
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if tc.csrf != "" {
			request.Header.Set("X-CSRF-Token", tc.csrf)
		}
		if tc.authorization != "" {
			request.Header.Set("Authorization", tc.authorization)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
	if !data.revoked || data.created.TenantID() != data.info.TenantID || data.created.MemberID() != data.info.MemberID {
		t.Fatal("cookie was not revoked or its verified actor was lost")
	}
}

func TestWritesRequireMemberCredentials(t *testing.T) {
	data := &memberSessionTestStore{}
	server := kratoshttp.NewServer()
	if err := registerFixture(server, Config{Identity: data, PlainHTTP: true, Definition: data}); err != nil {
		t.Fatal(err)
	}
	for _, authorization := range []string{"", "Bearer " + testToken} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/spaces", strings.NewReader(`{"name":"Private space"}`))
		request.Header.Set("Content-Type", "application/json")
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("write without a valid member credential returned %d: %s", response.Code, response.Body)
		}
	}
	if data.created.MemberID() != "" {
		t.Fatal("unauthenticated request reached the space command")
	}
}
