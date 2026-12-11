package identity

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestAuthSourceKeyBehindTrustedProxies(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("2001:db8:1::/64"),
	}
	for _, tc := range []struct {
		name      string
		peer      string
		forwarded []string
		want      string
	}{
		{"first untrusted hop", "192.0.2.10:443", []string{"198.51.100.1, 198.51.100.9, 192.0.2.11"}, "198.51.100.9"},
		{"untrusted peer", "198.51.100.9:443", []string{"192.0.2.11"}, "198.51.100.9"},
		{"split header", "[2001:db8:1::1]:443", []string{"2001:db8:2::7", "192.0.2.11"}, "2001:db8:2::7"},
		{"invalid boundary", "192.0.2.10:443", []string{"198.51.100.9, unknown"}, "192.0.2.10"},
		{"no untrusted address", "192.0.2.10:443", []string{"192.0.2.11"}, "192.0.2.10"},
		{"mapped peer", "[::ffff:192.0.2.10]:443", []string{"::ffff:198.51.100.9"}, "198.51.100.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/open/v1/auth/session", nil)
			req.RemoteAddr = tc.peer
			for _, value := range tc.forwarded {
				req.Header.Add("X-Forwarded-For", value)
			}
			if got := clientAddressKey(req, proxies); got != tc.want {
				t.Fatalf("source key = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrustedProxyAuthClientsHaveIndependentRateLimits(t *testing.T) {
	svc := &stubRateLimitIdentityService{}
	freeze := func(h *Handler) {
		h.rateLimiter.byIP.now = func() time.Time { return time.Unix(0, 0) }
	}
	srv := newRateLimitTestServer(svc, RateLimitConfig{IPPerMinute: 60, IPBurst: 1},
		WithTrustedAuthProxyCIDRs([]netip.Prefix{netip.MustParsePrefix("192.0.2.10/32")}), freeze)
	post := func(peer, forwarded string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/open/v1/auth/session",
			strings.NewReader(`{"login":"fixture@example.test","password":"test-password"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = peer
		req.Header.Set("X-Forwarded-For", forwarded)
		probe := httptest.NewRecorder()
		srv.ServeHTTP(probe, req)
		if probe.Code != want {
			t.Fatalf("login status = %d, want %d: %s", probe.Code, want, probe.Body.String())
		}
	}
	post("192.0.2.10:443", "198.51.100.9", http.StatusNoContent)
	post("192.0.2.10:443", "198.51.100.9", http.StatusTooManyRequests)
	post("192.0.2.10:443", "198.51.100.10", http.StatusNoContent)
	post("198.51.100.11:443", "198.51.100.12", http.StatusNoContent)
	post("198.51.100.11:443", "198.51.100.13", http.StatusTooManyRequests)
}
