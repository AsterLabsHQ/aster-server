package conf

import (
	"testing"
	"time"
)

func TestServiceTelemetry(t *testing.T) {
	env := map[string]string{
		"ONES_DATABASE_URL":          "postgres://localhost/test",
		"ONES_WORKER_METRIC_TENANTS": " private-a, private-b ",
	}
	for _, role := range backends {
		for _, override := range []string{"", "custom"} {
			env["ONES_OTEL_SERVICE_NAME"] = override
			api, err := Load(role, envFromMap(env))
			if err != nil {
				t.Fatal(err)
			}
			worker, err := LoadServiceWorker(role, envFromMap(env))
			if err != nil {
				t.Fatal(err)
			}
			want := "ones-" + string(role)
			if override != "" {
				want = override
			}
			if api.Telemetry.ServiceName != want || worker.Telemetry.ServiceName != want {
				t.Fatalf("%s service.name: API %s, worker %s, want %s", role, api.Telemetry.ServiceName, worker.Telemetry.ServiceName, want)
			}
			if api.Telemetry.BacklogDatabase != "shared" || worker.Telemetry.BacklogDatabase != "shared" {
				t.Fatalf("%s: API and worker must default to the shared database", role)
			}
			if !api.Worker.MetricTenants.IsEmpty() || worker.Worker.MetricTenants.Value() != "private-a,private-b" {
				t.Fatalf("%s: incorrect worker slot mapping", role)
			}
		}
	}
	env["ONES_WORKER_METRIC_TENANTS"] = "duplicate,duplicate"
	if _, err := LoadServiceWorker(RoleProject, envFromMap(env)); err == nil {
		t.Fatal("worker accepted duplicate tenant slots")
	}
}

func TestLegacyTelemetryNames(t *testing.T) {
	for _, role := range []Role{RoleServe, RoleWorkflowJobs, RoleFileJobs, RoleMediaJobs, RoleAutomation,
		RoleDeliverEvents, RoleRelayEvents, RoleRelayMessages, RoleProjectEvents, RoleMigrate, RoleOperator} {
		got := DefaultTelemetryConfig(role)
		if got.ServiceName != "ones" || got.BacklogDatabase != "shared" {
			t.Errorf("%s service.name = %q, backlog_database = %q, want ones and shared", role, got.ServiceName, got.BacklogDatabase)
		}
	}
	for _, role := range []Role{"sample", RoleBusinessGateway, RoleOpenAPIGateway} {
		if got := DefaultTelemetryConfig(role).ServiceName; got != "ones-"+string(role) {
			t.Errorf("%s service.name = %q, want ones-%s", role, got, role)
		}
	}
}

func TestWorkerBacklogDatabase(t *testing.T) {
	env := map[string]string{"ONES_DATABASE_URL": "postgres://localhost/test"}
	for _, tc := range []struct {
		role           Role
		override, want string
	}{
		{"sample", "", "sample"},
		{"sample", "shared", "shared"},
		{RoleProject, "app_eu-1", "app_eu-1"},
	} {
		env["ONES_OTEL_BACKLOG_DATABASE"] = tc.override
		cfg, err := LoadServiceWorker(tc.role, envFromMap(env))
		if err != nil || cfg.Telemetry.BacklogDatabase != tc.want {
			t.Fatalf("%s backlog_database = %q, want %q, err = %v", tc.role, cfg.Telemetry.BacklogDatabase, tc.want, err)
		}
	}
	for _, invalid := range []string{"postgres://localhost/test", "tenant.123", "123", "abcdefghijklmnopqrstuvwxyz1234567"} {
		env["ONES_OTEL_BACKLOG_DATABASE"] = invalid
		if _, err := LoadServiceWorker(RoleProject, envFromMap(env)); err == nil {
			t.Errorf("accepted invalid database alias %q", invalid)
		}
	}
}

func TestHTTPProcessConfiguration(t *testing.T) {
	env := map[string]string{
		"ONES_WORKFLOW_JOBS": "inline", "ONES_WORKER_ATTEMPT_TIMEOUT": "invalid",
		"ONES_IDENTITY_URL": "https://identity.test:9443/", "ONES_PROJECT_ADDR": "127.0.0.1:9382",
		"ONES_HTTP_ADDR": "127.0.0.1:9080", "ONES_OPENAPI_GATEWAY_ADDR": "127.0.0.1:9081",
		"ONES_AUTH_TRUSTED_PROXY_CIDRS": "127.0.0.1/32", "ONES_GATEWAY_TIMEOUT": "3s",
	}
	env["ONES_DATABASE_URL"] = "postgres://localhost/test"
	env["ONES_PROJECT_URL"] = "bad"
	seen := map[string]bool{}
	for _, role := range backends {
		cfg, err := Load(role, envFromMap(env))
		if err != nil || cfg.Discovery.Mode != DiscoveryStatic || cfg.Serve.InlineWorkflowJobs || seen[cfg.HTTP.Addr] ||
			cfg.HTTP.Timeout != 10*time.Second || len(cfg.HTTP.TrustedAuthProxyCIDRs) != 1 ||
			(role == RoleIdentity) != (cfg.Upstreams[RoleIdentity] == nil) {
			t.Fatalf("%s: unexpected backend configuration: %v", role, err)
		}
		if role == RoleProject && cfg.HTTP.Addr != env["ONES_PROJECT_ADDR"] {
			t.Errorf("wrong project listener: %s", cfg.HTTP.Addr)
		}
		seen[cfg.HTTP.Addr] = true
	}
}

func TestDiscoveryConfigIsolation(t *testing.T) {
	for _, mode := range []DiscoveryMode{DiscoveryDynamic, DiscoveryK8s} {
		t.Run(string(mode), func(t *testing.T) {
			env := map[string]string{"ONES_DISCOVERY_MODE": string(mode), "ONES_DATABASE_URL": "postgres://localhost/test"}
			getenv := func(key string) string {
				for _, role := range backends {
					if key == role.envPrefix()+"_URL" {
						t.Fatalf("RPC caller read %s", key)
					}
				}
				return env[key]
			}
			if _, err := Load(RoleIdentity, getenv); err == nil {
				t.Fatal("missing RPC files accepted")
			}
			env["ONES_RPC_CA"], env["ONES_RPC_CERT"], env["ONES_RPC_KEY"] = "ca", "cert", "key"
			for _, role := range backends {
				cfg, err := Load(role, getenv)
				if err != nil || len(cfg.Upstreams) != 0 || cfg.Discovery.Mode != mode || (role == RoleIdentity) != (cfg.Discovery.GRPCAddr != "") {
					t.Fatalf("backend %s discovery: %v", role, err)
				}
			}
		})
	}
	env := map[string]string{"ONES_DISCOVERY_MODE": "static", "ONES_DATABASE_URL": "postgres://localhost/test"}
	cfg, err := Load(RoleProject, envFromMap(env))
	if err != nil || cfg.Discovery.UsesRPC() || cfg.Upstreams[RoleIdentity] == nil {
		t.Fatalf("static identity origin: %v", err)
	}
	env["ONES_DISCOVERY_MODE"] = "typo"
	if _, err := Load(RoleProject, envFromMap(env)); err == nil {
		t.Fatal("invalid mode accepted")
	}
}
