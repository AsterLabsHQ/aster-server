package identity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

type stubRateLimitIdentityService struct {
	identitybiz.Repo
	loginCalls        int
	accountLoginCalls int
	inspectCalls      int
	completeCalls     int
	changePassCalls   int
	changeAcctCalls   int
	invitationLogin   string
	memberSession     identitybiz.MemberSession
	accountSession    identitybiz.AccountSession
}

func (s *stubRateLimitIdentityService) PasswordLogin(context.Context, string, identitybiz.PasswordLoginInput) (identitybiz.MemberSessionCredential, error) {
	s.loginCalls++
	return identitybiz.MemberSessionCredential{}, nil
}

func (s *stubRateLimitIdentityService) AccountPasswordLogin(context.Context, string, identitybiz.PasswordLoginInput) (identitybiz.AccountSessionCredential, *identitybiz.MemberSessionCredential, error) {
	s.accountLoginCalls++
	return identitybiz.AccountSessionCredential{}, nil, nil
}

func (s *stubRateLimitIdentityService) MemberPasswordSetup(context.Context, string, string) (identitybiz.PasswordSetupInvitation, error) {
	s.inspectCalls++
	return identitybiz.PasswordSetupInvitation{Login: s.invitationLogin}, nil
}

func (s *stubRateLimitIdentityService) CompleteMemberPasswordSetup(context.Context, string, string, string) (identitybiz.MemberSessionCredential, error) {
	s.completeCalls++
	return identitybiz.MemberSessionCredential{}, nil
}

func (s *stubRateLimitIdentityService) ResolveMemberSession(context.Context, string, string) (identitybiz.MemberSession, error) {
	return s.memberSession, nil
}

func (s *stubRateLimitIdentityService) ChangePassword(context.Context, authz.Subject, string, string, string) (identitybiz.MemberSessionCredential, error) {
	s.changePassCalls++
	return identitybiz.MemberSessionCredential{MemberSession: s.memberSession}, nil
}

func (s *stubRateLimitIdentityService) ResolveAccountSession(context.Context, string) (identitybiz.AccountSession, error) {
	return s.accountSession, nil
}

func (s *stubRateLimitIdentityService) ChangeAccountPassword(context.Context, string, string, string) (identitybiz.AccountSessionCredential, error) {
	s.changeAcctCalls++
	return identitybiz.AccountSessionCredential{AccountSession: s.accountSession}, nil
}

func newRateLimitTestServer(svc identitybiz.Repo, cfg RateLimitConfig, opts ...HandlerOption) *kratoshttp.Server {
	opts = append([]HandlerOption{WithRateLimitConfig(cfg)}, opts...)
	h := NewHandler(svc, false, Hooks{
		ResolveSite: func(context.Context, *http.Request) (Site, error) {
			return Site{TenantID: "tenant", Account: true, Single: true}, nil
		},
		JSONBodyLimit:   1 << 16,
		ValidIdentifier: func(string) bool { return true },
		RequestID:       func(kratoshttp.Context) (string, error) { return "req-1", nil },
		ObserveMember:   func(context.Context, string, string) {},
		ReadJSON: func(ctx kratoshttp.Context, _ int64, _ func([]byte) error, dst any) bool {
			return json.NewDecoder(ctx.Request().Body).Decode(dst) == nil
		},
		WriteError: func(ctx kratoshttp.Context, status int, code, message string) error {
			return ctx.JSON(status, map[string]string{"code": code, "message": message})
		},
		ReportError: func(ctx kratoshttp.Context, _ string, err error) error {
			if public, ok := errs.As(err); ok {
				return ctx.JSON(public.Status, map[string]string{"code": public.Code, "message": public.Message})
			}
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": err.Error()})
		},
	}, opts...)

	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	subject, _ := authz.NewMemberSubject("tenant", "member")
	for _, route := range h.Routes() {
		if route.Raw != nil {
			root.Handle(route.Entry.Method, route.Entry.Path, route.Raw)
		} else if route.Authorized != nil {
			authorized := route.Authorized
			root.Handle(route.Entry.Method, route.Entry.Path, func(ctx kratoshttp.Context) error {
				return authorized(ctx, subject, "req-1", "ones_member_fixture")
			})
		}
	}
	return srv
}

func TestPasswordSetupChargesValidatedAccountBudget(t *testing.T) {
	svc := &stubRateLimitIdentityService{invitationLogin: " Fixture@Example.Test "}
	srv := newRateLimitTestServer(svc, RateLimitConfig{
		IPPerMinute: 60, IPBurst: 10,
		LoginPerMinute: 60, LoginBurst: 1,
	})
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "192.0.2.10:6000"
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		return res
	}

	res := post("/open/v1/auth/password-setup:inspect", `{"token":"setup-fixture"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("valid inspection returned %d: %s", res.Code, res.Body.String())
	}
	res = post("/open/v1/auth/password-setup:complete", `{"token":"setup-fixture","password":"test-password"}`)
	if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), `"code":"rate_limit_exceeded"`) {
		t.Fatalf("setup completion did not share account budget: %d %s", res.Code, res.Body.String())
	}
	if svc.completeCalls != 0 {
		t.Fatalf("completed setup after rejecting its account budget: %d", svc.completeCalls)
	}
	res = post("/open/v1/auth/session", `{"login":"fixture@example.test","password":"test-password"}`)
	if res.Code != http.StatusTooManyRequests || svc.loginCalls != 0 {
		t.Fatalf("login did not share normalized setup budget: %d (service calls %d)", res.Code, svc.loginCalls)
	}
}

func TestAuthSourceKeyUsesOnlyDirectPeer(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/open/v1/auth/session", nil)
	req.RemoteAddr = "192.0.2.15:6000"
	req.Header.Set("Forwarded", "for=192.0.2.20")
	req.Header.Set("X-Forwarded-For", "192.0.2.21")
	req.Header.Set("X-Real-IP", "192.0.2.22")
	if got := clientAddressKey(req, nil); got != "192.0.2.15" {
		t.Fatalf("source key = %q, want direct TCP peer", got)
	}
}

func TestPublicAuthRateLimitingByIPAndLogin(t *testing.T) {
	svc := &stubRateLimitIdentityService{}
	srv := newRateLimitTestServer(svc, RateLimitConfig{
		IPPerMinute:    60,
		IPBurst:        3,
		LoginPerMinute: 60,
		LoginBurst:     2,
	})

	post := func(path, remoteAddr, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Normalized login bucket caps attempts across different source IPs.
	for i, ip := range []string{"192.0.2.1:1001", "192.0.2.2:1002"} {
		res := post("/open/v1/auth/session", ip, `{"login":" User@Example.Test ","password":"secret-password"}`)
		if res.Code != http.StatusNoContent {
			t.Fatalf("attempt %d unexpectedly rejected: %d %s", i+1, res.Code, res.Body.String())
		}
	}
	res := post("/open/v1/auth/session", "192.0.2.3:1003", `{"login":"user@example.test","password":"secret-password"}`)
	if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), `"rate_limit_exceeded"`) {
		t.Fatalf("expected 429 rate_limit_exceeded for normalized login bucket, got %d %s", res.Code, res.Body.String())
	}
	if svc.loginCalls != 2 {
		t.Fatalf("expected 2 service calls before login limit, got %d", svc.loginCalls)
	}

	// Use a separate account budget so this case isolates the source-IP limit.
	svc = &stubRateLimitIdentityService{invitationLogin: "setup.fixture@example.test"}
	srv = newRateLimitTestServer(svc, RateLimitConfig{
		IPPerMinute: 60, IPBurst: 3,
		LoginPerMinute: 60, LoginBurst: 5,
	})
	for i := range 3 {
		res := post("/open/v1/auth/password-setup:complete", "198.51.100.9:5000", `{"token":"ones_setup_abc","password":"valid-password-123"}`)
		if res.Code != http.StatusNoContent {
			t.Fatalf("setup attempt %d unexpectedly rejected: %d %s", i+1, res.Code, res.Body.String())
		}
	}
	res = post("/open/v1/auth/password-setup:complete", "198.51.100.9:5001", `{"token":"ones_setup_abc","password":"valid-password-123"}`)
	if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), `"rate_limit_exceeded"`) {
		t.Fatalf("expected 429 rate_limit_exceeded for IP bucket, got %d %s", res.Code, res.Body.String())
	}
	if svc.completeCalls != 3 {
		t.Fatalf("expected 3 complete calls before IP limit, got %d", svc.completeCalls)
	}
}

func (*stubRateLimitIdentityService) SignInMethods(_ context.Context, tenantID string) (identitybiz.SignInMethods, error) {
	return identitybiz.SignInMethods{Password: true, TenantName: "Organization of " + tenantID,
		Connections: []identitybiz.SignInConnection{{ID: "one", Name: "Company"}}}, nil
}

func TestSignInMethodsNameTheOrganization(t *testing.T) {
	server := newRateLimitTestServer(&stubRateLimitIdentityService{}, RateLimitConfig{})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/open/v1/auth/methods", nil))
	if want := `{"password":true,"tenantName":"Organization of tenant","connections":[{"id":"one","name":"Company"}]}`; response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("sign-in methods returned HTTP %d %s, want %s", response.Code, response.Body, want)
	}
}

func TestPasswordChangeRateLimiting(t *testing.T) {
	t.Run("member password change shares login budget with sign-in", func(t *testing.T) {
		svc := &stubRateLimitIdentityService{
			memberSession: identitybiz.MemberSession{TenantID: "tenant", MemberID: "member", Login: "alice"},
		}
		srv := newRateLimitTestServer(svc, RateLimitConfig{
			IPPerMinute: 60, IPBurst: 10,
			LoginPerMinute: 60, LoginBurst: 2,
		})
		send := func(method, path, remoteAddr, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = remoteAddr
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, req)
			return res
		}
		const payload = `{"currentPassword":"wrong-password","newPassword":"replacement-password"}`
		for i, ip := range []string{"192.0.2.1:1001", "192.0.2.2:1002"} {
			if res := send(http.MethodPut, "/open/v1/me/password", ip, payload); res.Code != http.StatusNoContent {
				t.Fatalf("member password change %d returned %d: %s", i+1, res.Code, res.Body)
			}
		}
		res := send(http.MethodPut, "/open/v1/me/password", "192.0.2.3:1003", payload)
		if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), `"rate_limit_exceeded"`) || svc.changePassCalls != 2 {
			t.Fatalf("expected 429 rate_limit_exceeded on member password change, got %d %s (calls=%d)", res.Code, res.Body, svc.changePassCalls)
		}
		res = send(http.MethodPost, "/open/v1/auth/session", "192.0.2.4:1004", `{"login":"alice","password":"secret-password"}`)
		if res.Code != http.StatusTooManyRequests || svc.loginCalls != 0 {
			t.Fatalf("member sign-in did not share login bucket with password change: %d (calls=%d)", res.Code, svc.loginCalls)
		}
	})

	t.Run("account password change enforces login and IP limits", func(t *testing.T) {
		const acctToken = "ones_account_fixture"
		svc := &stubRateLimitIdentityService{
			accountSession: identitybiz.AccountSession{UserID: "user-1", Login: "owner@example.test"},
		}
		srv := newRateLimitTestServer(svc, RateLimitConfig{
			IPPerMinute: 60, IPBurst: 10,
			LoginPerMinute: 60, LoginBurst: 2,
		})
		sendAccountChange := func(remoteAddr string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPut, "/open/v1/account/password",
				strings.NewReader(`{"currentPassword":"wrong-password","newPassword":"replacement-password"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", AccountSessionCSRF(acctToken))
			req.AddCookie(&http.Cookie{Name: AccountSessionCookieName(false), Value: acctToken})
			req.RemoteAddr = remoteAddr
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, req)
			return res
		}
		for i, ip := range []string{"198.51.100.1:2001", "198.51.100.2:2002"} {
			if res := sendAccountChange(ip); res.Code != http.StatusNoContent {
				t.Fatalf("account password change %d returned %d: %s", i+1, res.Code, res.Body)
			}
		}
		res := sendAccountChange("198.51.100.3:2003")
		if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), `"rate_limit_exceeded"`) || svc.changeAcctCalls != 2 {
			t.Fatalf("expected 429 rate_limit_exceeded on account password change, got %d %s (calls=%d)", res.Code, res.Body, svc.changeAcctCalls)
		}
		loginReq := httptest.NewRequest(http.MethodPost, "/open/v1/account/session",
			strings.NewReader(`{"login":"owner@example.test","password":"secret-password"}`))
		loginReq.Header.Set("Content-Type", "application/json")
		loginReq.RemoteAddr = "198.51.100.4:2004"
		loginRes := httptest.NewRecorder()
		srv.ServeHTTP(loginRes, loginReq)
		if loginRes.Code != http.StatusTooManyRequests || svc.accountLoginCalls != 0 {
			t.Fatalf("account sign-in did not share login bucket with password change: %d (calls=%d)", loginRes.Code, svc.accountLoginCalls)
		}

		// Isolate IP budget for both password-change endpoints.
		ipSvc := &stubRateLimitIdentityService{
			memberSession:  identitybiz.MemberSession{TenantID: "tenant", MemberID: "member", Login: "bob"},
			accountSession: identitybiz.AccountSession{UserID: "user-2", Login: "bob@example.test"},
		}
		ipSrv := newRateLimitTestServer(ipSvc, RateLimitConfig{
			IPPerMinute: 60, IPBurst: 1,
			LoginPerMinute: 60, LoginBurst: 5,
		})
		req := httptest.NewRequest(http.MethodPut, "/open/v1/me/password",
			strings.NewReader(`{"currentPassword":"wrong-password","newPassword":"replacement-password"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.9:3001"
		first := httptest.NewRecorder()
		ipSrv.ServeHTTP(first, req)
		if first.Code != http.StatusNoContent {
			t.Fatalf("first member password change returned %d: %s", first.Code, first.Body)
		}
		req2 := httptest.NewRequest(http.MethodPut, "/open/v1/account/password",
			strings.NewReader(`{"currentPassword":"wrong-password","newPassword":"replacement-password"}`))
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("X-CSRF-Token", AccountSessionCSRF(acctToken))
		req2.AddCookie(&http.Cookie{Name: AccountSessionCookieName(false), Value: acctToken})
		req2.RemoteAddr = "203.0.113.9:3002"
		second := httptest.NewRecorder()
		ipSrv.ServeHTTP(second, req2)
		if second.Code != http.StatusTooManyRequests || !strings.Contains(second.Body.String(), `"rate_limit_exceeded"`) || ipSvc.changeAcctCalls != 0 {
			t.Fatalf("IP bucket did not throttle second password change: %d %s (calls=%d)", second.Code, second.Body, ipSvc.changeAcctCalls)
		}
	})
}
