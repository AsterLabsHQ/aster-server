package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/memberoidc"
	"ones.local/backend/internal/store"
)

const testMemberToken = "ones_member_fixture_only"

type testMemberOIDC struct {
	exchanged bool
}

func (*testMemberOIDC) Issuer() string { return "https://login.example.test" }

func (*testMemberOIDC) AuthorizationURL(state, _, _ string) string {
	return "https://login.example.test/authorize?state=" + state
}

func (o *testMemberOIDC) Exchange(_ context.Context, code, nonce, verifier string) (memberoidc.Identity, error) {
	if code != "idp-code" || nonce != "saved-nonce" || verifier != "saved-verifier" {
		return memberoidc.Identity{}, errors.New("unexpected login exchange parameters")
	}
	o.exchanged = true
	return memberoidc.Identity{Subject: "oidc-subject", ClientID: "client-fixture", SessionID: "session-fixture"}, nil
}

func (*testMemberOIDC) VerifyLogout(_ context.Context, token string) (memberoidc.Logout, error) {
	if token != "test-provider-logout-token" {
		return memberoidc.Logout{}, errors.New("invalid logout")
	}
	return memberoidc.Logout{ClientID: "client-fixture", SessionID: "session-fixture", Subject: "oidc-subject"}, nil
}

type memberSessionTestStore struct {
	Store
	consumed        bool
	revoked         bool
	providerLogouts int
	created         store.Principal
	info            store.MemberSession
}

func (*memberSessionTestStore) ActiveTenantMember(context.Context, store.Principal) (bool, error) {
	return false, nil
}

func (s *memberSessionTestStore) StartMemberLogin(_ context.Context, tenant, issuer string) (store.MemberLoginAttempt, error) {
	if tenant != s.info.TenantID || issuer != "https://login.example.test" {
		return store.MemberLoginAttempt{}, errors.New("unexpected tenant or issuer")
	}
	return store.MemberLoginAttempt{State: "saved-state", BrowserToken: "browser-binding", ExpiresAt: s.info.ExpiresAt}, nil
}

func (s *memberSessionTestStore) ConsumeMemberLogin(_ context.Context, state, browser string) (store.MemberLoginChallenge, error) {
	if state != "saved-state" || browser != "browser-binding" || s.consumed {
		return store.MemberLoginChallenge{}, &store.Error{Code: "invalid_member_login", Status: 401}
	}
	s.consumed = true
	return store.MemberLoginChallenge{TenantID: s.info.TenantID, Issuer: "https://login.example.test", Nonce: "saved-nonce", PKCEVerifier: "saved-verifier"}, nil
}

func (s *memberSessionTestStore) CreateMemberSession(_ context.Context, tenant, issuer, subject string, provider store.MemberSessionProvider) (store.MemberSessionCredential, error) {
	if tenant != s.info.TenantID || issuer != "https://login.example.test" || subject != "oidc-subject" ||
		provider.ClientID != "client-fixture" || provider.SessionID != "session-fixture" {
		return store.MemberSessionCredential{}, errors.New("unexpected verified identity")
	}
	return store.MemberSessionCredential{Token: testMemberToken, MemberSession: s.info}, nil
}

func (s *memberSessionTestStore) RevokeMemberProviderSession(_ context.Context, issuer string, provider store.MemberSessionProvider, subject string) error {
	if issuer != "https://login.example.test" || provider.ClientID != "client-fixture" || provider.SessionID != "session-fixture" || subject != "oidc-subject" {
		return errors.New("unexpected logout claims")
	}
	s.providerLogouts++
	return nil
}

func TestMemberBackchannelLogoutAcquiresOnlyVerifiedProviderClaims(t *testing.T) {
	data := &memberSessionTestStore{}
	server := kratoshttp.NewServer()
	if err := Register(server, data, Config{MemberOIDC: &testMemberOIDC{}}); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/open/v1/auth/oidc/backchannel-logout"
	const contentType = "application/x-www-form-urlencoded"
	validForm := url.Values{"logout_token": {"test-provider-logout-token"}, "extra": {"ignored"}}.Encode()
	for _, tc := range []struct {
		path, media, form string
		status, calls     int
	}{
		{endpoint, "application/json", validForm, 400, 0},
		{endpoint + "?logout_token=ignored", contentType, validForm, 400, 0},
		{endpoint, contentType, "", 400, 0},
		{endpoint, contentType, validForm + "&logout_token=duplicate", 400, 0},
		{endpoint, contentType, "logout_token=%", 400, 0},
		{endpoint, contentType, "logout_token=invalid", 400, 0},
		{endpoint, contentType, "logout_token=" + strings.Repeat("x", maxMemberLogoutForm), 400, 0},
		{endpoint, contentType, validForm, 200, 1},
		{endpoint, contentType, validForm, 200, 2},
	} {
		request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.form))
		request.Header.Set("Content-Type", tc.media)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || data.providerLogouts != tc.calls || strings.Contains(response.Body.String(), "test-provider-logout-token") {
			t.Fatalf("logout returned %d and dispatched %d times, want %d and %d", response.Code, data.providerLogouts, tc.status, tc.calls)
		}
	}
}

func (s *memberSessionTestStore) ResolveMemberSession(_ context.Context, token string) (store.MemberSession, error) {
	if token != testMemberToken || s.revoked {
		return store.MemberSession{}, &store.Error{Code: "invalid_member_session", Status: 401}
	}
	return s.info, nil
}

func (s *memberSessionTestStore) RevokeMemberSession(_ context.Context, token string) error {
	if token != testMemberToken {
		return errors.New("unexpected session to revoke")
	}
	s.revoked = true
	return nil
}

func (s *memberSessionTestStore) CreateSpace(_ context.Context, actor store.Principal, name string) (store.Space, error) {
	s.created = actor
	return store.Space{ID: "result", Name: name}, nil
}

func TestMemberLoginBindsBrowserTenantAndMutation(t *testing.T) {
	data := &memberSessionTestStore{info: store.MemberSession{TenantID: "real-tenant", MemberID: "real-member", Name: "Fixture", ExpiresAt: time.Now().Add(time.Hour)}}
	provider := &testMemberOIDC{}
	server := kratoshttp.NewServer()
	if err := Register(server, data, Config{MemberOIDC: provider}); err != nil {
		t.Fatal(err)
	}
	start := httptest.NewRecorder()
	server.ServeHTTP(start, httptest.NewRequest(http.MethodGet, "/open/v1/auth/oidc/start?tenantId=real-tenant", nil))
	browserCookies := start.Result().Cookies()
	if start.Code != http.StatusFound || len(browserCookies) != 1 || browserCookies[0].Name != "__Host-ones_oidc_browser" ||
		!browserCookies[0].HttpOnly || !browserCookies[0].Secure || browserCookies[0].Domain != "" || browserCookies[0].Path != "/" ||
		start.Header().Get("Location") != "https://login.example.test/authorize?state=saved-state" {
		t.Fatalf("unexpected login redirect %d", start.Code)
	}
	const callback = MemberOIDCCallbackPath + "?code=idp-code&state=saved-state"
	wrong := httptest.NewRequest(http.MethodGet, callback, nil)
	wrong.AddCookie(&http.Cookie{Name: browserCookies[0].Name, Value: "wrong-browser"})
	failed := httptest.NewRecorder()
	server.ServeHTTP(failed, wrong)
	if failed.Code != http.StatusUnauthorized || provider.exchanged || data.consumed {
		t.Fatalf("unbound browser could consume the login: %d", failed.Code)
	}
	reply := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, callback, nil)
	request.AddCookie(browserCookies[0])
	server.ServeHTTP(reply, request)
	var sessionCookie *http.Cookie
	for _, cookie := range reply.Result().Cookies() {
		if cookie.Name == "__Host-ones_session" {
			sessionCookie = cookie
		}
	}
	if reply.Code != http.StatusNoContent || sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure ||
		sessionCookie.SameSite != http.SameSiteLaxMode || !provider.exchanged || reply.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unexpected member callback %d", reply.Code)
	}
	state := httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/open/v1/auth/session", nil)
	request.AddCookie(sessionCookie)
	server.ServeHTTP(state, request)
	var info struct {
		store.MemberSession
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
	if !data.revoked || data.created.TenantID != data.info.TenantID || data.created.MemberID != data.info.MemberID {
		t.Fatal("cookie was not revoked or its verified actor was lost")
	}
}

func TestDisabledBootstrapCredentialCannotAuthenticate(t *testing.T) {
	for _, config := range []Config{
		{TenantID: "tenant", MemberID: "disabled", Demo: true},
		{TenantID: "tenant", MemberID: "disabled", BearerToken: testToken},
	} {
		server := kratoshttp.NewServer()
		if err := Register(server, &memberSessionTestStore{}, config); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, "/open/v1/event-types", nil)
		if config.BearerToken != "" {
			request.Header.Set("Authorization", "Bearer "+config.BearerToken)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("disabled bootstrap member authenticated: %d", response.Code)
		}
	}
}

func TestAnonymousDemoRejectsForeignBrowserWrites(t *testing.T) {
	data := &memberSessionTestStore{}
	server := testServer(t, data, true)
	for _, tc := range []struct {
		origin, site, csrf string
		want               int
	}{
		{"https://outside.example.test", "cross-site", "", 403},
		{"", "cross-site", "", 403},
		{"http://localhost:5173", "same-site", "", 201},
		{"", "", "", 201},
		{"http://localhost:5173", "same-site", "stale-member-session", 401},
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/spaces", strings.NewReader(`{"name":"Origin check"}`))
		request.Header.Set("Content-Type", "application/json")
		if tc.origin != "" {
			request.Header.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			request.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if tc.csrf != "" {
			request.Header.Set("X-CSRF-Token", tc.csrf)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Fatalf("unexpected result for origin %q: %d", tc.origin, response.Code)
		}
	}
}

func TestHTMLMemberLoginReturnsOnlyToWorkbench(t *testing.T) {
	data := &memberSessionTestStore{info: store.MemberSession{
		TenantID: "real-tenant", MemberID: "real-member", Name: "Fixture", ExpiresAt: time.Now().Add(time.Hour),
	}}
	server := kratoshttp.NewServer()
	if err := Register(server, data, Config{MemberOIDC: &testMemberOIDC{}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/open/v1/auth/oidc/start?tenantId=real-tenant", nil)
	request.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	start := httptest.NewRecorder()
	server.ServeHTTP(start, request)
	browserCookies := start.Result().Cookies()
	if start.Code != http.StatusFound || len(browserCookies) != 1 {
		t.Fatalf("HTML start did not reach the IdP: %d", start.Code)
	}
	callback := MemberOIDCCallbackPath + "?code=idp-code&state=saved-state&returnTo=https://outside.example.test"
	request = httptest.NewRequest(http.MethodGet, callback, nil)
	request.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	request.AddCookie(browserCookies[0])
	reply := httptest.NewRecorder()
	server.ServeHTTP(reply, request)
	if reply.Code != http.StatusSeeOther || reply.Header().Get("Location") != "/" || len(reply.Result().Cookies()) != 2 {
		t.Fatalf("HTML login did not set the cookie and return to the workbench: %d", reply.Code)
	}
	server = testServer(t, data, true)
	request = httptest.NewRequest(http.MethodGet, "/open/v1/auth/oidc/start?tenantId=real-tenant", nil)
	request.Header.Set("Accept", "text/html")
	reply = httptest.NewRecorder()
	server.ServeHTTP(reply, request)
	if reply.Code != http.StatusSeeOther || reply.Header().Get("Location") != "/?login=unavailable" {
		t.Fatalf("unavailable HTML login did not return a fixed error: %d", reply.Code)
	}
	request = httptest.NewRequest(http.MethodGet, "/open/v1/auth/oidc/start?tenantId=real-tenant", nil)
	request.Header.Set("Accept", "text/html;q=0.0,application/json")
	reply = httptest.NewRecorder()
	server.ServeHTTP(reply, request)
	if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), "member_login_unavailable") {
		t.Fatalf("JSON login error contract changed: %d", reply.Code)
	}
}
