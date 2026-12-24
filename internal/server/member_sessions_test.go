package server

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

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const testMemberToken = "ones_member_fixture_only"

type memberSessionTestStore struct {
	identitybiz.Repo
	definitionTestService
	revoked bool
	created definitionbiz.Actor
	info    identitybiz.MemberSession
}

func (*memberSessionTestStore) ActiveTenantMember(context.Context, testworld.Actor) (bool, error) {
	return false, nil
}

func (*memberSessionTestStore) ResolveMemberAccessToken(context.Context, string, string) (authz.Subject, error) {
	return authz.Subject{}, errs.Unauthorized("invalid_member_access_token", "invalid member access token")
}

func (s *memberSessionTestStore) PasswordLogin(_ context.Context, tenant string, input identitybiz.PasswordLoginInput) (identitybiz.MemberSessionCredential, error) {
	if tenant != s.info.TenantID || input.Login != "test-login" || input.Password != "fixture-password" {
		return identitybiz.MemberSessionCredential{}, errs.Unauthorized("invalid_login_credentials", "invalid credentials")
	}
	return identitybiz.MemberSessionCredential{Token: testMemberToken, MemberSession: s.info}, nil
}

func (s *memberSessionTestStore) ResolveMemberSession(_ context.Context, tenant, token string) (identitybiz.MemberSession, error) {
	if token != testMemberToken || tenant != s.info.TenantID || s.revoked {
		return identitybiz.MemberSession{}, errs.Unauthorized("invalid_member_session", "invalid session")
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

func (s *memberSessionTestStore) RenewMemberSession(_ context.Context, tenant, token string) (identitybiz.MemberSession, error) {
	if token != testMemberToken || tenant != s.info.TenantID || s.revoked {
		return identitybiz.MemberSession{}, errs.Unauthorized("invalid_member_session", "invalid session")
	}
	return s.info, nil
}

func (s *memberSessionTestStore) ActiveMemberSessions(_ context.Context, actor authz.Subject, token string) ([]identitybiz.ActiveMemberSession, error) {
	if token != testMemberToken || actor.MemberID() != s.info.MemberID {
		return nil, errors.New("the list needs the token of the current session")
	}
	return []identitybiz.ActiveMemberSession{{ID: "here", Current: true}}, nil
}

func (s *memberSessionTestStore) EndMemberSession(_ context.Context, _ authz.Subject, token, sessionID string) error {
	if token != testMemberToken || sessionID != "other" {
		return errors.New("unexpected session to end")
	}
	return nil
}

func (s *memberSessionTestStore) EndOtherMemberSessions(_ context.Context, _ authz.Subject, token string) error {
	if token != testMemberToken {
		return errors.New("unexpected current session")
	}
	return nil
}

func (s *memberSessionTestStore) CreateSpace(_ context.Context, actor definitionbiz.Actor, name string, _ ...string) (definitionbiz.Space, error) {
	s.created = actor
	return definitionbiz.Space{ID: "result", Name: name}, nil
}

func TestMemberLoginBindsBrowserTenantAndMutation(t *testing.T) {
	data := &memberSessionTestStore{info: identitybiz.MemberSession{TenantID: "real-tenant", MemberID: "real-member", Name: "Fixture", ExpiresAt: time.Now().Add(time.Hour)}}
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
		identitybiz.MemberSession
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
		{http.MethodGet, "/open/v1/me/sessions", "", "", "", 200},
		{http.MethodDelete, "/open/v1/me/sessions/other", "", "", "", 403},
		{http.MethodDelete, "/open/v1/me/sessions/other", "", info.CSRFToken, "", 204},
		{http.MethodPost, "/open/v1/me/sessions:end-others", "", info.CSRFToken, "", 204},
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

func TestMemberSessionLoginField(t *testing.T) {
	for _, tc := range []struct {
		name      string
		login     string
		wantField bool
	}{
		{"local login present", "alice.chen", true},
		{"no local login omitted", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &memberSessionTestStore{info: identitybiz.MemberSession{
				TenantID:  "real-tenant",
				MemberID:  "real-member",
				Name:      "Alice",
				Login:     tc.login,
				ExpiresAt: time.Now().Add(time.Hour),
			}}
			server := kratoshttp.NewServer()
			if err := registerFixture(server, Config{Identity: data, TenantLookup: fixtureTenants{single: data.info.TenantID}, Definition: data}); err != nil {
				t.Fatal(err)
			}
			cookie := &http.Cookie{Name: "__Host-ones_session", Value: testMemberToken}
			getReq := httptest.NewRequest(http.MethodGet, "/open/v1/auth/session", nil)
			getReq.AddCookie(cookie)
			getRes := httptest.NewRecorder()
			server.ServeHTTP(getRes, getReq)
			if getRes.Code != http.StatusOK {
				t.Fatalf("GET session returned %d: %s", getRes.Code, getRes.Body)
			}
			var csrf struct {
				CSRFToken string `json:"csrfToken"`
			}
			if err := json.Unmarshal(getRes.Body.Bytes(), &csrf); err != nil || csrf.CSRFToken == "" {
				t.Fatalf("failed to read CSRF token: %v %s", err, getRes.Body)
			}
			renewReq := httptest.NewRequest(http.MethodPost, "/open/v1/auth/session:renew", nil)
			renewReq.AddCookie(cookie)
			renewReq.Header.Set("X-CSRF-Token", csrf.CSRFToken)
			renewRes := httptest.NewRecorder()
			server.ServeHTTP(renewRes, renewReq)
			if renewRes.Code != http.StatusOK {
				t.Fatalf("POST session:renew returned %d: %s", renewRes.Code, renewRes.Body)
			}
			for _, body := range [][]byte{getRes.Body.Bytes(), renewRes.Body.Bytes()} {
				var raw map[string]any
				if err := json.Unmarshal(body, &raw); err != nil {
					t.Fatalf("unmarshal session JSON: %v", err)
				}
				got, present := raw["login"]
				if present != tc.wantField || (tc.wantField && got != tc.login) {
					t.Fatalf("session login field present=%t value=%v, want present=%t value=%q (%s)", present, got, tc.wantField, tc.login, body)
				}
			}
		})
	}
}
