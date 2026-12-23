package identity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

type stubRateLimitIdentityService struct {
	identitybiz.Repo
	loginCalls      int
	inspectCalls    int
	completeCalls   int
	invitationLogin string
}

func (s *stubRateLimitIdentityService) PasswordLogin(context.Context, string, identitybiz.PasswordLoginInput) (identitybiz.MemberSessionCredential, error) {
	s.loginCalls++
	return identitybiz.MemberSessionCredential{}, nil
}

func (s *stubRateLimitIdentityService) MemberPasswordSetup(context.Context, string, string) (identitybiz.PasswordSetupInvitation, error) {
	s.inspectCalls++
	return identitybiz.PasswordSetupInvitation{Login: s.invitationLogin}, nil
}

func (s *stubRateLimitIdentityService) CompleteMemberPasswordSetup(context.Context, string, string, string) (identitybiz.MemberSessionCredential, error) {
	s.completeCalls++
	return identitybiz.MemberSessionCredential{}, nil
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
	for _, route := range h.Routes() {
		if route.Raw != nil {
			root.Handle(route.Entry.Method, route.Entry.Path, route.Raw)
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

func (*stubRateLimitIdentityService) TenantName(_ context.Context, tenantID string) (string, error) {
	return "Organization of " + tenantID, nil
}

func TestSignInMethodsNameTheOrganization(t *testing.T) {
	server := newRateLimitTestServer(&stubRateLimitIdentityService{}, RateLimitConfig{})
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/open/v1/auth/methods", nil))
	if want := `{"password":true,"tenantName":"Organization of tenant"}`; response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("sign-in methods returned HTTP %d %s, want %s", response.Code, response.Body, want)
	}
}
