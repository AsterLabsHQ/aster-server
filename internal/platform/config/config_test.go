package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func envFromMap(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func validTestWebhookKey() string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x2a}, 32))
}

func TestRoleDefaultsAndOverridesAcrossAllProcessRoles(t *testing.T) {
	dsn := "postgres://ones:unit-fixture-pass@127.0.0.1:5432/ones_test?sslmode=disable"
	key := validTestWebhookKey()

	cases := []struct {
		role            Role
		env             map[string]string
		wantMaxOpen     int
		wantMaxIdle     int
		wantHTTPTimeout time.Duration
		wantAttempt     time.Duration
		wantMigrate     time.Duration
	}{
		{
			role:            RoleServe,
			env:             map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen:     16,
			wantMaxIdle:     8,
			wantHTTPTimeout: 10 * time.Second,
		},
		{
			role:        RoleWorkflowJobs,
			env:         map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen: 12,
			wantMaxIdle: 6,
		},
		{
			role:        RoleAutomation,
			env:         map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen: 8,
			wantMaxIdle: 4,
			wantAttempt: 15 * time.Second,
		},
		{
			role:        RoleDeliverEvents,
			env:         map[string]string{"ONES_DATABASE_URL": dsn, "ONES_WEBHOOK_SIGNING_KEY": key},
			wantMaxOpen: 8,
			wantMaxIdle: 4,
			wantAttempt: 20 * time.Second,
		},
		{
			role:        RoleRelayEvents,
			env:         map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen: 6,
			wantMaxIdle: 3,
		},
		{
			role:        RoleProjectEvents,
			env:         map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen: 6,
			wantMaxIdle: 3,
		},
		{
			role:        RoleMigrate,
			env:         map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen: 2,
			wantMaxIdle: 1,
			wantMigrate: 30 * time.Second,
		},
		{
			role:        RoleOperator,
			env:         map[string]string{"ONES_DATABASE_URL": dsn},
			wantMaxOpen: 4,
			wantMaxIdle: 2,
		},
	}

	for _, tc := range cases {
		t.Run(string(tc.role), func(t *testing.T) {
			cfg, err := Load(tc.role, envFromMap(tc.env))
			if err != nil {
				t.Fatalf("Load(%s) failed: %v", tc.role, err)
			}
			if cfg.Database.MaxOpenConns != tc.wantMaxOpen || cfg.Database.MaxIdleConns != tc.wantMaxIdle {
				t.Fatalf("pool = (%d,%d), want (%d,%d)", cfg.Database.MaxOpenConns, cfg.Database.MaxIdleConns, tc.wantMaxOpen, tc.wantMaxIdle)
			}
			if tc.wantHTTPTimeout != 0 && cfg.HTTP.Timeout != tc.wantHTTPTimeout {
				t.Fatalf("HTTP timeout = %v, want %v", cfg.HTTP.Timeout, tc.wantHTTPTimeout)
			}
			if tc.wantAttempt != 0 && cfg.Worker.AttemptTimeout != tc.wantAttempt {
				t.Fatalf("worker attempt timeout = %v, want %v", cfg.Worker.AttemptTimeout, tc.wantAttempt)
			}
			if tc.wantMigrate != 0 && cfg.Migrate.Timeout != tc.wantMigrate {
				t.Fatalf("migrate timeout = %v, want %v", cfg.Migrate.Timeout, tc.wantMigrate)
			}
		})
	}
}

func TestServeOverridesAndPoolClamping(t *testing.T) {
	cfg, err := Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL":           "postgres://ones:unit-fixture-pass@127.0.0.1:5432/ones_test?sslmode=disable",
		"ONES_DB_MAX_OPEN_CONNS":      "4",
		"ONES_DB_CONN_MAX_LIFETIME":   "45m",
		"ONES_DB_CONN_MAX_IDLE_TIME":  "2m",
		"ONES_DB_CONNECT_TIMEOUT":     "12s",
		"ONES_HTTP_ADDR":              "127.0.0.1:9090",
		"ONES_HTTP_TIMEOUT":           "25s",
		"ONES_PLAIN_HTTP":             "1",
		"ONES_WORKFLOW_JOBS":          "external",
		"ONES_WEBHOOK_SIGNING_KEY":    validTestWebhookKey(),
		"ONES_OIDC_DISCOVERY_TIMEOUT": "7s",
	}))
	if err != nil {
		t.Fatalf("Load(serve) failed: %v", err)
	}
	if cfg.Database.MaxOpenConns != 4 || cfg.Database.MaxIdleConns != 4 {
		t.Fatalf("expected MaxIdleConns clamped to 4, got (%d,%d)", cfg.Database.MaxOpenConns, cfg.Database.MaxIdleConns)
	}
	if cfg.Database.ConnMaxLifetime != 45*time.Minute || cfg.Database.ConnMaxIdleTime != 2*time.Minute || cfg.Database.ConnectTimeout != 12*time.Second {
		t.Fatalf("unexpected DB durations: %+v", cfg.Database)
	}
	if cfg.HTTP.Addr != "127.0.0.1:9090" || cfg.HTTP.Timeout != 25*time.Second || !cfg.HTTP.PlainHTTP {
		t.Fatalf("unexpected HTTP config: %+v", cfg.HTTP)
	}
	if cfg.Serve.InlineWorkflowJobs || cfg.Webhook.SigningKey.Len() != 32 || cfg.OIDC.DiscoveryTimeout != 7*time.Second {
		t.Fatalf("unexpected serve overrides: inline=%t keyLen=%d oidc=%v", cfg.Serve.InlineWorkflowJobs, cfg.Webhook.SigningKey.Len(), cfg.OIDC.DiscoveryTimeout)
	}
}

func TestValidationDiagnosticsAndRoleIsolation(t *testing.T) {
	dsn := "postgres://ones:unit-fixture-pass@127.0.0.1:5432/ones_test?sslmode=disable"

	// deliver-events requires ONES_WEBHOOK_SIGNING_KEY
	_, err := Load(RoleDeliverEvents, envFromMap(map[string]string{"ONES_DATABASE_URL": dsn}))
	var valErr *ValidationError
	if !errors.As(err, &valErr) || !strings.Contains(err.Error(), "ONES_WEBHOOK_SIGNING_KEY") {
		t.Fatalf("deliver-events missing signing key error = %v", err)
	}

	// Non-serve roles ignore invalid ONES_WORKFLOW_JOBS and ONES_HTTP_TIMEOUT
	for _, role := range []Role{RoleWorkflowJobs, RoleAutomation, RoleRelayEvents, RoleProjectEvents} {
		if _, err := Load(role, envFromMap(map[string]string{
			"ONES_DATABASE_URL":  dsn,
			"ONES_WORKFLOW_JOBS": "invalid",
			"ONES_HTTP_TIMEOUT":  "bogus",
		})); err != nil {
			t.Errorf("role %s unexpectedly failed on serve-only settings: %v", role, err)
		}
	}

	// Explicit MaxIdle > MaxOpen must be rejected
	_, err = Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL":      dsn,
		"ONES_DB_MAX_OPEN_CONNS": "4",
		"ONES_DB_MAX_IDLE_CONNS": "8",
	}))
	if !errors.As(err, &valErr) || !strings.Contains(err.Error(), "ONES_DB_MAX_IDLE_CONNS") {
		t.Fatalf("expected MaxIdle > MaxOpen error, got %v", err)
	}

	// Plain HTTP requires loopback IP
	_, err = Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL": dsn,
		"ONES_HTTP_ADDR":    "0.0.0.0:8080",
		"ONES_PLAIN_HTTP":   "1",
	}))
	if !errors.As(err, &valErr) || !strings.Contains(err.Error(), "ONES_PLAIN_HTTP") {
		t.Fatalf("expected plain HTTP loopback error, got %v", err)
	}

	// Invalid secret values must never be echoed in error diagnostics
	rawBadSecret := "super-secret-invalid-webhook-value"
	_, err = Load(RoleDeliverEvents, envFromMap(map[string]string{
		"ONES_DATABASE_URL":        dsn,
		"ONES_WEBHOOK_SIGNING_KEY": rawBadSecret,
	}))
	if err == nil || strings.Contains(err.Error(), rawBadSecret) {
		t.Fatalf("validation error leaked raw secret or passed: %v", err)
	}
}

func TestSecretRedactionInFormattingJSONAndLogs(t *testing.T) {
	dbPasswordFixture := strings.Repeat("p", 12) + "-fixture"
	oidcTokenFixture := strings.Repeat("o", 12) + "-fixture"
	rawKey := validTestWebhookKey()
	dsn := fmt.Sprintf("postgres://ones:%s@db.internal:5432/ones_prod?sslmode=require&password=%s", dbPasswordFixture, dbPasswordFixture)

	cfg, err := Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL":        dsn,
		"ONES_WEBHOOK_SIGNING_KEY": rawKey,
		"ONES_OIDC_ISSUER":         "https://idp.example",
		"ONES_OIDC_CLIENT_ID":      "ones-client",
		"ONES_OIDC_CLIENT_SECRET":  oidcTokenFixture,
		"ONES_OIDC_REDIRECT_URL":   "https://ones.example/open/v1/auth/oidc/callback",
	}))
	if err != nil {
		t.Fatalf("Load(serve) failed: %v", err)
	}

	formatted := fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg)
	jsonBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal(cfg) failed: %v", err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.LogAttrs(t.Context(), slog.LevelInfo, "startup", cfg.LogAttrs()...)

	for _, output := range []struct {
		name string
		text string
	}{
		{"fmt", formatted},
		{"json", string(jsonBytes)},
		{"slog", logBuf.String()},
		{"redactedDSN", cfg.Database.RedactedURL()},
	} {
		for _, secret := range []string{dbPasswordFixture, oidcTokenFixture, rawKey} {
			if strings.Contains(output.text, secret) {
				t.Errorf("%s leaked secret %q: %s", output.name, secret, output.text)
			}
		}
	}

	if !strings.Contains(cfg.Database.RedactedURL(), "db.internal:5432/ones_prod") {
		t.Fatalf("RedactedURL lost host/db diagnostic target: %q", cfg.Database.RedactedURL())
	}

	// Keyword-value libpq DSN redaction
	kvRedacted := RedactDSN("host=db.internal port=5432 user=ones password='my secret pass' dbname=ones")
	if strings.Contains(kvRedacted, "my secret pass") || !strings.Contains(kvRedacted, "host=db.internal") || !strings.Contains(kvRedacted, "password=[REDACTED]") {
		t.Fatalf("unexpected libpq redacted DSN: %q", kvRedacted)
	}
}

func TestRoleForCommandCoverage(t *testing.T) {
	for cmd, want := range map[string]Role{
		"":                         RoleServe,
		"serve":                    RoleServe,
		"run-workflow-jobs":        RoleWorkflowJobs,
		"run-automation":           RoleAutomation,
		"deliver-events":           RoleDeliverEvents,
		"relay-events":             RoleRelayEvents,
		"project-events":           RoleProjectEvents,
		"migrate":                  RoleMigrate,
		"import-holidays":          RoleOperator,
		"create-tenant":            RoleOperator,
		"rebuild-event-projection": RoleOperator,
	} {
		got, ok := RoleForCommand(cmd)
		if !ok || got != want {
			t.Errorf("RoleForCommand(%q) = (%q, %t), want (%q, true)", cmd, got, ok, want)
		}
	}
	if _, ok := RoleForCommand("unknown-command"); ok {
		t.Fatal("RoleForCommand accepted unknown command")
	}
}
