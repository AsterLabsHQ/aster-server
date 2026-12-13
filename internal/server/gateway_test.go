package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/gateway"
)

var backendRoles = []conf.Role{conf.RoleIdentity, conf.RoleProject, conf.RoleWorkItem, conf.RolePlanning, conf.RoleInsights}

func httpRoleConfig(t *testing.T, role conf.Role) conf.Config {
	t.Helper()
	cfg, err := conf.Load(role, func(key string) string {
		if key == "ONES_DATABASE_URL" {
			return "postgres://localhost/unused"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func gatewayFixture(t *testing.T, cfg conf.Config, upstream string) http.Handler {
	t.Helper()
	if upstream != "" {
		for _, owner := range backendRoles {
			cfg.Upstreams[owner], _ = url.Parse(upstream)
		}
	}
	routes := gateway.BusinessRoutes()
	if cfg.Role == conf.RoleOpenAPIGateway {
		routes = gateway.OpenAPIRoutes()
	}
	srv, cleanup, err := gateway.NewHTTPServer(cfg, slog.New(slog.DiscardHandler), routes, discovery.Discovery{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return srv
}

func TestBackendRoutePartition(t *testing.T) {
	owners := map[kratoshttp.RouteInfo]conf.Role{}
	for _, role := range backendRoles {
		cfg := httpRoleConfig(t, role)
		srv, cleanup, err := NewBackendHTTPServer(cfg, Config{}, slog.New(slog.DiscardHandler), discovery.Discovery{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		health := false
		count := 0
		if err := srv.WalkRoute(func(route kratoshttp.RouteInfo) error {
			if route.Path == "/healthz" {
				health = true
				return nil
			}
			if previous := owners[route]; previous != "" {
				t.Errorf("%v shared by %s and %s", route, previous, role)
			}
			owners[route] = role
			count++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !health || count == 0 {
			t.Errorf("empty service or missing health: %s", role)
		}
		t.Logf("%s: %d operations plus health", role, count)
	}
	for _, entry := range AuthorizationHTTPEntries() {
		key := kratoshttp.RouteInfo{Method: entry.Method, Path: entry.Path}
		if key.Path != "/healthz" && owners[key] == "" {
			t.Errorf("no owner for %v", key)
		}
	}
	for path, want := range map[string]conf.Role{
		"/open/v1/me": conf.RoleIdentity, "/open/v1/projects": conf.RoleProject,
		"/open/v1/my-work": conf.RoleWorkItem, "/open/v1/holiday-calendars": conf.RolePlanning,
		"/open/v1/me/recent-items": conf.RoleInsights,
	} {
		if got := owners[kratoshttp.RouteInfo{Method: "GET", Path: path}]; got != want {
			t.Errorf("%s: got %s, want %s", path, got, want)
		}
	}
}

func TestGatewayContractIsolation(t *testing.T) {
	want, err := GatewayCatalog()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("gateway/routes_gen.go")
	if err != nil || !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) {
		t.Fatal("stale gateway catalog, run go generate ./internal/server")
	}

	template := regexp.MustCompile(`\{[^}]+\}`)
	for _, role := range []conf.Role{conf.RoleBusinessGateway, conf.RoleOpenAPIGateway} {
		cfg := httpRoleConfig(t, role)
		for _, owner := range backendRoles {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Owner", string(owner))
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(upstream.Close)
			cfg.Upstreams[owner], _ = url.Parse(upstream.URL)
		}
		gateway := gatewayFixture(t, cfg, "")
		count := 0
		for _, b := range authorizationHTTPBindings(service{}) {
			e := b.entry
			req := httptest.NewRequest(e.Method, template.ReplaceAllString(e.Path, httpTestRecordID), nil)
			allow := true
			if role == conf.RoleOpenAPIGateway {
				allow = e.Path == "/healthz" || e.Path == "/oauth/token" || e.Credentials.Allows(authz.CredentialInstallationToken)
				if e.Path == "/oauth/token" {
					req.SetBasicAuth("client", "fixture")
				} else {
					req.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
				}
			} else {
				switch e.Credentials {
				case authz.CredentialAgentRun, authz.CredentialAgentRuntime, authz.CredentialInstallationToken, authz.CredentialInstallationSecret:
					allow = false
				}
			}
			rec := httptest.NewRecorder()
			gateway.ServeHTTP(rec, req)
			if !allow {
				if rec.Code != 404 || rec.Header().Get("X-Owner") != "" {
					t.Errorf("%s exposed %s %s: status %d, owner %q", role, e.Method, e.Path, rec.Code, rec.Header().Get("X-Owner"))
				}
				continue
			}
			count++
			if rec.Code != 204 || rec.Header().Get("X-Owner") != string(b.owner) {
				t.Errorf("%s %s %s: got %d %s, expected %s", role, e.Method, e.Path, rec.Code, rec.Header().Get("X-Owner"), b.owner)
			}
		}
		t.Logf("%s: %d operations including health", role, count)
	}
}

func TestGatewayForwarding(t *testing.T) {
	const target = "/open/v1/search?query=a%2Bb&tag=one&tag=two"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.RequestURI != target || r.Host != "studio.example.test" || string(body) != "streamed body" ||
			r.Header.Get("Idempotency-Key") != "operation" || r.Header.Get("Origin") != "https://studio.example.test" ||
			r.Header.Get("X-Forwarded-For") != "192.0.2.1" || r.Header.Get("X-Forwarded-Host") != r.Host ||
			r.Header.Get("X-Forwarded-Proto") != "http" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Real-IP") != "" ||
			len(r.Header.Get("X-Request-ID")) != 32 || r.Header.Get("Traceparent") == "" {
			t.Error("request context, headers, query or body changed")
		}
		if r.Header.Get("Authorization") == "" {
			if r.Header.Get("Cookie") != "ones_session=fixture" || r.Header.Get("X-CSRF-Token") != "csrf" {
				t.Error("missing session or CSRF token")
			}
		} else if r.Header.Get("Authorization") != "Bearer "+oauthTestAccessToken || r.Header.Get("Cookie") != "" {
			t.Error("unexpected installation credentials")
		}
		w.Header().Set("X-Request-ID", r.Header.Get("X-Request-ID"))
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("Location", "/redirect")
		w.WriteHeader(307)
		_, _ = io.WriteString(w, "response")
	}))
	defer upstream.Close()
	for _, role := range []conf.Role{conf.RoleBusinessGateway, conf.RoleOpenAPIGateway} {
		gw := gatewayFixture(t, httpRoleConfig(t, role), upstream.URL)
		req := httptest.NewRequest("POST", target, strings.NewReader("streamed body"))
		req.Host = "studio.example.test"
		for _, header := range []string{"X-Real-IP", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Request-ID"} {
			req.Header.Set(header, "forged")
		}
		req.Header.Set("Origin", "https://studio.example.test")
		req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		req.Header.Set("Idempotency-Key", "operation")
		req.Header.Set("Cookie", "ones_session=fixture")
		req.Header.Set("X-CSRF-Token", "csrf")
		if role == conf.RoleOpenAPIGateway {
			req.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		}
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != 307 || rec.Header().Get("Location") != "/redirect" || len(rec.Header().Values("Set-Cookie")) != 2 ||
			len(rec.Header().Values("X-Request-ID")) != 1 || rec.Body.String() != "response" {
			t.Fatalf("unexpected proxy response: %d, %s", rec.Code, rec.Body)
		}
	}
}

func TestGatewayIsolationAndUpstreamFailures(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	cfg := httpRoleConfig(t, conf.RoleOpenAPIGateway)
	cfg.HTTP.Timeout = 60 * time.Millisecond
	open := gatewayFixture(t, cfg, slow.URL)
	business := gatewayFixture(t, httpRoleConfig(t, conf.RoleBusinessGateway), slow.URL)
	check := func(gateway http.Handler, target, auth string, status int, code string) {
		t.Helper()
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("Cookie", "ones_session=fixture")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		gateway.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s: %d, want %d", target, rec.Code, status)
		}
		if code != "" {
			var problem errorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem.Code != code || problem.RequestID == "" ||
				problem.RequestID != rec.Header().Get("X-Request-ID") || strings.Contains(rec.Body.String(), "127.0.0.1") ||
				rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: invalid error %s", target, rec.Body)
			}
		}
	}
	check(business, "/open/v1/me", oauthTestAccessToken, 401, "unauthenticated")
	check(open, "/open/v1/me", testToken, 401, "unauthenticated")
	check(open, "/open/v1/me", "", 401, "unauthenticated")
	for _, target := range []string{"/debug/pprof/", "/open/v1/unknown", "/open/v1/%2e%2e/me", "/open/v1%2fme", "/open//v1/me"} {
		check(open, target, oauthTestAccessToken, 404, "")
	}
	check(open, "/open/v1/me", oauthTestAccessToken, 504, "timeout")
	slow.Close()
	check(open, "/open/v1/me", oauthTestAccessToken, 502, "upstream_unavailable")
}

func TestGatewayLogsUpstreamFailure(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleOpenAPIGateway)
	cfg.Upstreams[conf.RoleIdentity] = &url.URL{Scheme: "hidden-scheme", Host: "hidden-host"}
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	srv, cleanup, err := gateway.NewHTTPServer(cfg, logger, gateway.OpenAPIRoutes(), discovery.Discovery{})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	req := httptest.NewRequest(http.MethodGet, "/open/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response := httptest.NewRecorder()
	srv.ServeHTTP(response, req)
	entry := decodeSingleAccessLog(t, &output)
	if response.Code != http.StatusBadGateway || entry["error_code"] != "upstream_unavailable" ||
		entry["error_type"] == nil || entry["error_chain"] == nil || strings.Count(output.String(), `"error_type"`) != 1 ||
		strings.Contains(output.String(), "hidden-") || strings.Contains(output.String(), oauthTestAccessToken) {
		t.Fatalf("unexpected gateway failure log: %s", &output)
	}
}

func TestGatewayStreamsBeforeCompletion(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer up.Close()
	gw := httptest.NewServer(gatewayFixture(t, httpRoleConfig(t, conf.RoleBusinessGateway), up.URL))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", gw.URL+"/open/v1/projects", nil)
	resp, err := gw.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "first" {
		t.Fatalf("stream stalled: %v", err)
	}
}

func TestGatewayTrustedEdge(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleBusinessGateway)
	cfg.HTTP.TrustedAuthProxyCIDRs = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-For") != "198.51.100.1, 192.0.2.1" ||
			r.Header.Get("X-Forwarded-Proto") != "https" || r.Host != "studio.example.test" {
			t.Error("trusted TLS terminator metadata lost")
		}
		w.WriteHeader(204)
	}))
	defer up.Close()
	gw := gatewayFixture(t, cfg, up.URL)
	for _, tc := range []struct {
		host, connection string
		status           int
	}{
		{"studio.example.test", "keep-alive", 204},
		{"other.example.test", "", 404},
		{"studio.example.test", "keep-alive, Authorization", 400},
	} {
		req := httptest.NewRequest("GET", "/open/v1/me", nil)
		req.Host = "studio.example.test"
		req.Header.Set("X-Forwarded-Host", tc.host)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-For", "198.51.100.1")
		req.Header.Set("Connection", tc.connection)
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("unexpected trusted proxy result: %d, want %d", rec.Code, tc.status)
		}
	}
}

func TestGatewayRejectsOppositeCatalog(t *testing.T) {
	cfg := httpRoleConfig(t, conf.RoleBusinessGateway)
	if _, cleanup, err := gateway.NewHTTPServer(cfg, slog.New(slog.DiscardHandler), gateway.OpenAPIRoutes(), discovery.Discovery{}); err == nil {
		cleanup()
		t.Fatal("business gateway accepted the installation catalog")
	}
}
