package server

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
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

func TestBackendRoutePartition(t *testing.T) {
	owners := map[kratoshttp.RouteInfo]conf.Role{}
	for _, role := range backendRoles {
		cfg := httpRoleConfig(t, role)
		srv, cleanup, err := NewBackendHTTPServer(cfg, Config{}, slog.New(slog.DiscardHandler), discovery.Discovery{}, nil)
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
	got, err := os.ReadFile("../../api/gateway.sha256")
	if err != nil || strings.TrimSpace(string(got)) != fmt.Sprintf("%x", sha256.Sum256(want)) {
		t.Fatal("authorization catalog differs from the locked external gateway")
	}
	// The executable tests run in the gateway module. Verify both projections
	// against the independently frozen policy inventory here on every change.
	baseline, err := os.ReadFile("../../tools/protogen/baseline.tsv")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(baseline)), "\n")[2:]
	bindings := authorizationHTTPBindings(service{})
	if len(lines) != len(bindings) {
		t.Fatal("operation count changed")
	}
	for i, b := range bindings {
		cells := strings.Split(lines[i], "\t")
		for j, role := range []conf.Role{conf.RoleBusinessGateway, conf.RoleOpenAPIGateway} {
			if fmt.Sprint(gatewayAllows(role, b.entry)) != cells[4+j] || string(b.owner) != cells[3] || b.entry.Method != cells[0] || b.entry.Path != cells[1] {
				t.Errorf("%s projection mismatch: %s %s", role, cells[0], cells[1])
			}
		}
	}
}
