package api

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
)

type resolvedSubjectHTTPStore struct {
	testStore
	member, installation store.Principal
	session              store.MemberSession
}

func (s *resolvedSubjectHTTPStore) ResolveMemberAccessToken(context.Context, string) (store.Principal, error) {
	return s.member, nil
}

func (s *resolvedSubjectHTTPStore) ResolveApplicationToken(_ context.Context, token string) (authz.InstallationBearer, error) {
	subject, err := s.installation.AuthorizationSubject()
	if err != nil {
		return authz.InstallationBearer{}, nil
	}
	// An invalid resolver response must still be rejected by the HTTP boundary.
	bearer, _ := authz.NewInstallationBearer(subject, sha256.Sum256([]byte(token)))
	return bearer, nil
}

func (s *resolvedSubjectHTTPStore) ResolveMemberSession(context.Context, string) (store.MemberSession, error) {
	return s.session, nil
}

func TestAuthorizationHTTPRejectsMismatchedCredentialSubjects(t *testing.T) {
	member := store.Principal{TenantID: "tenant", MemberID: "member"}
	installation := store.Principal{TenantID: "tenant", AppID: "app", InstallationID: "install"}
	for _, test := range []struct {
		name, token  string
		actor        store.Principal
		wantAccepted bool
	}{
		{"member token bound to an installation", testToken, installation, false},
		{"installation token bound to a member", oauthTestAccessToken, member, false},
		{"installation without installation coordinate", oauthTestAccessToken, store.Principal{TenantID: "tenant", AppID: "app"}, false},
		{"mixed coordinates", oauthTestAccessToken, store.Principal{TenantID: "tenant", MemberID: "member", AppID: "app", InstallationID: "install"}, false},
		{"member without tenant coordinate", testToken, store.Principal{MemberID: "member"}, false},
		{"valid member", testToken, member, true},
		{"valid installation", oauthTestAccessToken, installation, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := &resolvedSubjectHTTPStore{member: test.actor, installation: test.actor}
			server := kratoshttp.NewServer()
			if err := Register(server, data, Config{OpenPlatform: testOpenPlatform(data)}); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/open/v1/projects", nil)
			req.Header.Set("Authorization", "Bearer "+test.token)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, req)
			if test.wantAccepted {
				if response.Code != http.StatusOK || data.projectPrincipal.TenantID != test.actor.TenantID ||
					data.projectPrincipal.MemberID != test.actor.MemberID || data.projectPrincipal.AppID != test.actor.AppID ||
					data.projectPrincipal.InstallationID != test.actor.InstallationID || data.projectPrincipal.RequestID == "" {
					t.Fatalf("matching credential did not reach its handler: HTTP %d %s", response.Code, response.Body)
				}
				return
			}
			if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" ||
				!strings.Contains(response.Body.String(), `"code":"unauthenticated"`) || data.projectPrincipal.TenantID != "" {
				t.Fatalf("invalid subject reached its handler or disclosed a different error: HTTP %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestAuthorizationHTTPPreservesPathCSRFAndSessionOrdering(t *testing.T) {
	data := &resolvedSubjectHTTPStore{
		member:       store.Principal{TenantID: "tenant", MemberID: "member"},
		installation: store.Principal{TenantID: "tenant", AppID: "app", InstallationID: "install"},
		session:      store.MemberSession{TenantID: "tenant", MemberID: "member"},
	}
	server := kratoshttp.NewServer()
	if err := Register(server, data, Config{OpenPlatform: testOpenPlatform(data)}); err != nil {
		t.Fatal(err)
	}
	const invalidPath = "/open/v1/tenant/members/invalid%20member/access-tokens"
	const memberPath = "/open/v1/tenant/members/member/access-tokens"
	const sessionToken = store.MemberSessionTokenPrefix + "fixture-session"
	cookie := &http.Cookie{Name: (service{secureCookies: true}).sessionCookieName(), Value: sessionToken}
	for _, test := range []struct {
		name, path, bearer, code string
		session, csrf            bool
		status                   int
	}{
		{"authentication before path", invalidPath, "", "unauthenticated", false, false, http.StatusUnauthorized},
		{"installation denial before path", invalidPath, oauthTestAccessToken, "application_operation_forbidden", false, false, http.StatusForbidden},
		{"session CSRF before path", invalidPath, "", "csrf_token_required", true, false, http.StatusForbidden},
		{"valid session reaches path check", invalidPath, "", "invalid_path", true, true, http.StatusBadRequest},
		{"path before member token session denial", invalidPath, testToken, "invalid_path", false, false, http.StatusBadRequest},
		{"member bearer denied on valid session path", memberPath, testToken, "session_required", false, false, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, test.path, nil)
			if test.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+test.bearer)
			}
			if test.session {
				req.AddCookie(cookie)
			}
			if test.csrf {
				req.Header.Set("X-CSRF-Token", memberSessionCSRF(sessionToken))
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, req)
			if response.Code != test.status || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) ||
				response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("got HTTP %d %s, want %d %s", response.Code, response.Body, test.status, test.code)
			}
		})
	}
}
