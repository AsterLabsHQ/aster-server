package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestPersonalAccountSubdomainSignInAndHandoffOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	identityService := newIdentityTestService(db)
	const email, password = "two-organizations@example.test", "fixture password for subdomains"
	a, err := identityService.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "host-alpha", Name: "Alpha", OwnerEmail: email, OwnerName: "Personal owner",
	})
	must(t, err)
	b, err := identityService.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "host-beta", Name: "Beta", OwnerEmail: email, OwnerName: "Personal owner",
	})
	must(t, err)
	_, err = identityService.CompleteAccountPasswordSetup(ctx, a.Setup.Token, password)
	must(t, err)

	handler := kratoshttp.NewServer()
	must(t, api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: identityService}, identityService)))
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := browserFixtureClient(t, server)
	const auth = "/open/v1/auth/session"
	const accountPath = "/open/v1/account/session"
	alpha := "https://" + orgTestHost("host-alpha")
	beta := "https://" + orgTestHost("host-beta")
	account := testOrgAddresses.AccountOrigin()
	body, err := json.Marshal(map[string]string{"login": email, "password": password})
	must(t, err)

	do := func(method, target, mime, origin, csrf, body string, status int) ([]byte, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
		must(t, err)
		if mime != "" {
			req.Header.Set("Content-Type", mime)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := client.Do(req)
		must(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		must(t, err)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, req.URL.Path, resp.StatusCode, status, raw)
		}
		return raw, resp.Header.Clone()
	}
	assertMember := func(origin, wantTenant, wantMember string) {
		t.Helper()
		raw, _ := do(http.MethodGet, origin+auth, "", "", "", "", http.StatusOK)
		var member identitybiz.MemberSession
		must(t, json.Unmarshal(raw, &member))
		if member.TenantID != wantTenant || member.MemberID != wantMember || member.Login != email {
			t.Fatalf("session bound to %q/%q login=%q, want %q/%q login=%q", member.TenantID, member.MemberID, member.Login, wantTenant, wantMember, email)
		}
	}

	// Direct personal sign-in on an organization creates only its member cookie.
	do(http.MethodPost, alpha+auth, "application/json", alpha, "", string(body), http.StatusNoContent)
	assertMember(alpha, a.TenantID, a.MemberID)
	do(http.MethodGet, account+accountPath, "", "", "", "", http.StatusUnauthorized)
	do(http.MethodGet, beta+auth, "", "", "", "", http.StatusUnauthorized)
	do(http.MethodPost, account+accountPath, "application/json", account, "", string(body), http.StatusNoContent)
	raw, _ := do(http.MethodGet, account+accountPath, "", "", "", "", http.StatusOK)
	var session struct {
		CSRFToken string
		Login     string
	}
	must(t, json.Unmarshal(raw, &session))
	if session.CSRFToken == "" || session.Login != email {
		t.Fatalf("account session missing CSRF proof or login: %+v", session)
	}

	_, headers := do(http.MethodGet, beta+"/open/v1/auth/enter", "", "", "", "", http.StatusSeeOther)
	entry, err := url.Parse(headers.Get("Location"))
	must(t, err)
	state := entry.Query().Get("state")
	if state == "" || entry.Scheme+"://"+entry.Host != account || entry.Path != "/open/v1/account/enter" {
		t.Fatal("organization did not start browser handoff at the configured account center")
	}
	issue, err := json.Marshal(map[string]string{"state": state})
	must(t, err)
	raw, headers = do(http.MethodPost, account+"/open/v1/account/enter:issue", "application/json",
		account, session.CSRFToken, string(issue), http.StatusOK)
	if headers.Get("Referrer-Policy") != "strict-origin" || headers.Get("Cache-Control") != "no-store" {
		t.Fatal("handoff form has incorrect browser headers")
	}
	match := regexp.MustCompile(`name="ticket" value="([^"]+)"`).FindSubmatch(raw)
	if len(match) != 2 || !strings.Contains(string(raw), `action="`+beta+`/open/v1/auth/enter:complete"`) {
		t.Fatal("handoff form is not scoped to the target organization")
	}
	form := url.Values{"state": {state}, "ticket": {string(match[1])}}.Encode()
	_, headers = do(http.MethodPost, beta+"/open/v1/auth/enter:complete", "application/x-www-form-urlencoded",
		account, "", form, http.StatusSeeOther)
	if headers.Get("Location") != "/" {
		t.Fatal("handoff returned an unexpected redirect")
	}
	assertMember(beta, b.TenantID, b.MemberID)

	// A renewal extends a session under the same token, up to seven days after sign-in.
	type sessionState struct {
		CSRFToken                 string
		Login                     string
		ExpiresAt, RenewableUntil time.Time
	}
	read := func(method, target, origin, csrf string) sessionState {
		t.Helper()
		raw, headers := do(method, target, "", origin, csrf, "", http.StatusOK)
		var state sessionState
		must(t, json.Unmarshal(raw, &state))
		if state.Login != email {
			t.Errorf("%s %s returned login %q, want %q", method, target, state.Login, email)
		}
		if (method == http.MethodPost) != (headers.Get("Set-Cookie") != "") {
			t.Errorf("%s %s sets the cookie %q", method, target, headers.Get("Set-Cookie"))
		}
		return state
	}
	age := func(signedIn, left string) {
		t.Helper()
		now := time.Now()
		_, err := db.ExecContext(ctx, `UPDATE account_sessions SET authenticated_at=$3::timestamptz-$1::interval, expires_at=$3::timestamptz+$2::interval`, signedIn, left, now)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE member_sessions SET authenticated_at=$3::timestamptz-$1::interval, created_at=$3::timestamptz-$1::interval,
			expires_at=$3::timestamptz+$2::interval`, signedIn, left, now)
		must(t, err)
	}
	lasts := func(state sessionState, left time.Duration) {
		t.Helper()
		if difference := time.Until(state.ExpiresAt) - left; difference.Abs() > time.Minute {
			t.Errorf("the session ends at %v, want %v from now", state.ExpiresAt, left)
		}
	}
	before := read(http.MethodGet, beta+auth, "", "")
	lasts(before, 8*time.Hour)
	age("7 hours", "1 hour")
	do(http.MethodPost, beta+auth+":renew", "", beta, "", "", http.StatusForbidden)
	do(http.MethodPost, beta+auth+":renew", "", beta, "wrong", "", http.StatusForbidden)
	do(http.MethodPost, account+accountPath+":renew", "", account, "wrong", "", http.StatusForbidden)
	lasts(read(http.MethodGet, beta+auth, "", ""), time.Hour)
	for range 2 {
		renewed := read(http.MethodPost, beta+auth+":renew", beta, before.CSRFToken)
		lasts(renewed, 8*time.Hour)
		if renewed.CSRFToken != before.CSRFToken || !renewed.RenewableUntil.After(renewed.ExpiresAt.AddDate(0, 0, 6)) {
			t.Errorf("the renewed session is %+v", renewed)
		}
	}
	lasts(read(http.MethodGet, account+accountPath, "", ""), 8*time.Hour)
	lasts(read(http.MethodGet, alpha+auth, "", ""), time.Hour)
	age("6 days 22 hours", "1 hour")
	lasts(read(http.MethodPost, account+accountPath+":renew", account, session.CSRFToken), 2*time.Hour)
	lasts(read(http.MethodGet, beta+auth, "", ""), time.Hour)
	limited := read(http.MethodPost, beta+auth+":renew", beta, before.CSRFToken)
	lasts(limited, 2*time.Hour)
	if !limited.ExpiresAt.Equal(limited.RenewableUntil) {
		t.Errorf("the session ends at %v, want its limit %v", limited.ExpiresAt, limited.RenewableUntil)
	}

	do(http.MethodDelete, account+accountPath, "", account, session.CSRFToken, "", http.StatusNoContent)
	do(http.MethodGet, beta+auth, "", "", "", "", http.StatusUnauthorized)
	do(http.MethodPost, beta+auth+":renew", "", beta, before.CSRFToken, "", http.StatusUnauthorized)
	assertMember(alpha, a.TenantID, a.MemberID)
	age("9 hours", "-1 hour")
	do(http.MethodPost, alpha+auth+":renew", "", alpha, before.CSRFToken, "", http.StatusUnauthorized)
}

func browserFixtureClient(t *testing.T, server *httptest.Server) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	must(t, err)
	endpoint, err := url.Parse(server.URL)
	must(t, err)
	transport := server.Client().Transport.(*http.Transport).Clone()
	// Route the reserved public fixture names to the local HTTPS listener,
	// while still authenticating that listener with httptest's certificate.
	transport.TLSClientConfig.ServerName = endpoint.Hostname()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, endpoint.Host)
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport: transport,
		Jar:       jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
