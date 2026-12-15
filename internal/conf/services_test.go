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
		if err != nil || cfg.Serve.InlineWorkflowJobs || seen[cfg.HTTP.Addr] ||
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
	env := map[string]string{"ONES_DISCOVERY_MODE": "dynamic", "ONES_IDENTITY_URL": "invalid", "ONES_DATABASE_URL": "postgres://localhost/test"}
	if _, err := Load(RoleIdentity, envFromMap(env)); err == nil {
		t.Fatal("missing mTLS files accepted")
	}
	env["ONES_RPC_CA"], env["ONES_RPC_CERT"], env["ONES_RPC_KEY"] = "ca", "cert", "key"
	for _, role := range backends {
		cfg, err := Load(role, envFromMap(env))
		if err != nil || len(cfg.Upstreams) != 0 || !cfg.Discovery.Dynamic || (role == RoleIdentity) != (cfg.Discovery.GRPCAddr != "") {
			t.Fatalf("backend %s discovery: %v", role, err)
		}
	}
	env["ONES_DISCOVERY_MODE"] = "typo"
	if _, err := Load(RoleProject, envFromMap(env)); err == nil {
		t.Fatal("invalid mode accepted")
	}
}
