package identity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/identity"
)

type stubRateLimitIdentityService struct {
	Service
	loginCalls    int
	inspectCalls  int
	completeCalls int
}

func (s *stubRateLimitIdentityService) PasswordLogin(context.Context, domain.PasswordLoginInput) (domain.MemberSessionCredential, error) {
	s.loginCalls++
	return domain.MemberSessionCredential{}, nil
}

func (s *stubRateLimitIdentityService) PasswordSetupInvitation(context.Context, string) (domain.PasswordSetupInvitation, error) {
	s.inspectCalls++
	return domain.PasswordSetupInvitation{}, nil
}

func (s *stubRateLimitIdentityService) CompletePasswordSetup(context.Context, string, string) (domain.MemberSessionCredential, error) {
	s.completeCalls++
	return domain.MemberSessionCredential{}, nil
}

func newRateLimitTestServer(svc Service, cfg RateLimitConfig) *kratoshttp.Server {
	h := NewHandler(svc, nil, false, Hooks{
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
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"message": err.Error()})
		},
	}, WithRateLimitConfig(cfg))

	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	for _, route := range h.Routes() {
		if route.Raw != nil {
			root.Handle(route.Entry.Method, route.Entry.Path, route.Raw)
		}
	}
	return srv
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

	// Client IP bucket caps setup endpoints from the same IP.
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
