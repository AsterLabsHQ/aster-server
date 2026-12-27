package conf

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

func TestServiceWorkerPool(t *testing.T) {
	for _, tc := range []struct {
		name               string
		open, idle         string
		wantOpen, wantIdle int
	}{
		{"default", "", "", 8, 4},
		{"explicit", "14", "7", 14, 7},
		{"clamp idle", "2", "", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadServiceWorker(RoleProject, envFromMap(map[string]string{
				"ONES_DATABASE_URL":      "postgres://localhost/ones_test",
				"ONES_DB_MAX_OPEN_CONNS": tc.open,
				"ONES_DB_MAX_IDLE_CONNS": tc.idle,
			}))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Database.MaxOpenConns != tc.wantOpen || cfg.Database.MaxIdleConns != tc.wantIdle {
				t.Fatalf("worker pool = (%d,%d), want (%d,%d)", cfg.Database.MaxOpenConns, cfg.Database.MaxIdleConns, tc.wantOpen, tc.wantIdle)
			}
		})
	}
}

func TestOnesWorkerDisabledQueues(t *testing.T) {
	env := map[string]string{
		"ONES_DATABASE_URL":        "postgres://localhost/ones_test",
		"ONES_WORKFLOW_JOBS":       "external",
		"ONES_WEBHOOK_SIGNING_KEY": validTestWebhookKey(),
		"ONES_MEDIA_LAUNCHER_URL":  "https://media.test",
		"ONES_MEDIA_CA":            "ca", "ONES_MEDIA_CERT": "crt", "ONES_MEDIA_KEY": "key",
		"ONES_WORKER_DISABLED_QUEUES": " workflow_upgrade , file_verify ",
	}
	for _, role := range []Role{RoleServe, RoleWorkflowJobs, RoleFileJobs, RoleMediaJobs, RoleAutomation, RoleDeliverEvents} {
		cfg, err := Load(role, envFromMap(env))
		if err != nil || !slices.Equal(cfg.Worker.DisabledQueues, []string{"workflow_upgrade", "file_verify"}) {
			t.Fatalf("%s: disabled queues %v, err=%v", role, cfg.Worker.DisabledQueues, err)
		}
	}
	for _, raw := range []string{"private,", "private, ,q", "private, private"} {
		env["ONES_WORKER_DISABLED_QUEUES"] = raw
		if _, err := Load(RoleWorkflowJobs, envFromMap(env)); err == nil || !strings.Contains(err.Error(), "ONES_WORKER_DISABLED_QUEUES") || strings.Contains(err.Error(), "private") {
			t.Fatalf("expected redacted validation error, got %v", err)
		}
		if _, err := Load(RoleMigrate, envFromMap(env)); err != nil {
			t.Fatalf("migrate should ignore disabled queues: %v", err)
		}
	}
}

func TestWorkerMetricTenants(t *testing.T) {
	load := func(role Role, raw string) (Config, error) {
		return Load(role, envFromMap(map[string]string{
			"ONES_DATABASE_URL":          "postgres://localhost/ones_test",
			"ONES_WORKFLOW_JOBS":         "external",
			"ONES_WEBHOOK_SIGNING_KEY":   validTestWebhookKey(),
			"ONES_WORKER_METRIC_TENANTS": raw,
		}))
	}
	for _, role := range []Role{RoleServe, RoleWorkflowJobs, RoleFileJobs, RoleAutomation, RoleDeliverEvents} {
		for raw, want := range map[string]string{"": "", " private-b, private-a ": "private-b,private-a"} {
			cfg, err := load(role, raw)
			if err != nil || cfg.Worker.MetricTenants.Value() != want || strings.Contains(fmt.Sprintf("%+v", cfg.Worker), "private-") {
				t.Fatalf("%s: invalid slot mapping or redaction: %+v, %v", role, cfg.Worker, err)
			}
		}
		for _, raw := range []string{"private-a,", "private-a, private-a", "private-a,1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16"} {
			if _, err := load(role, raw); err == nil || !strings.Contains(err.Error(), "ONES_WORKER_METRIC_TENANTS") || strings.Contains(err.Error(), "private-") {
				t.Fatalf("%s: expected redacted validation error, got %v", role, err)
			}
		}
	}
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
			role:        RoleRelayMessages,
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

func TestMigrationSchema(t *testing.T) {
	for _, tc := range []struct {
		role         Role
		schema, want string
	}{
		{RoleMigrate, "", "public"},
		{RoleMigrate, "app", "app"},
		{RoleOperator, "app", ""},
	} {
		cfg, err := Load(tc.role, envFromMap(map[string]string{
			"ONES_DATABASE_URL": "dbname=test", "ONES_MIGRATION_SCHEMA": tc.schema,
		}))
		if err != nil || cfg.Database.MigrationSchema != tc.want {
			t.Errorf("role %s: schema=%q, want %q: %v", tc.role, cfg.Database.MigrationSchema, tc.want, err)
		}
	}
}

func TestServeOverridesAndPoolClamping(t *testing.T) {
	cfg, err := Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL":          "postgres://ones:unit-fixture-pass@127.0.0.1:5432/ones_test?sslmode=disable",
		"ONES_DB_MAX_OPEN_CONNS":     "4",
		"ONES_DB_CONN_MAX_LIFETIME":  "45m",
		"ONES_DB_CONN_MAX_IDLE_TIME": "2m",
		"ONES_DB_CONNECT_TIMEOUT":    "12s",
		"ONES_HTTP_ADDR":             "127.0.0.1:9090",
		"ONES_HTTP_TIMEOUT":          "25s",
		"ONES_PLAIN_HTTP":            "1",
		"ONES_WORKFLOW_JOBS":         "external",
		"ONES_WEBHOOK_SIGNING_KEY":   validTestWebhookKey(),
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
	if cfg.Serve.InlineWorkflowJobs || cfg.Webhook.SigningKey.Len() != 32 {
		t.Fatalf("unexpected serve overrides: inline=%t keyLen=%d", cfg.Serve.InlineWorkflowJobs, cfg.Webhook.SigningKey.Len())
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
	for _, role := range []Role{RoleWorkflowJobs, RoleAutomation, RoleRelayMessages} {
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
	rawKey := validTestWebhookKey()
	dsn := fmt.Sprintf("postgres://ones:%s@db.internal:5432/ones_prod?sslmode=require&password=%s", dbPasswordFixture, dbPasswordFixture)

	cfg, err := Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL":        dsn,
		"ONES_WEBHOOK_SIGNING_KEY": rawKey,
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
		for _, secret := range []string{dbPasswordFixture, rawKey} {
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
		"":                     RoleServe,
		"serve":                RoleServe,
		"run-workflow-jobs":    RoleWorkflowJobs,
		"run-automation":       RoleAutomation,
		"deliver-events":       RoleDeliverEvents,
		"relay-messages":       RoleRelayMessages,
		"migrate":              RoleMigrate,
		"import-holidays":      RoleOperator,
		"create-tenant":        RoleOperator,
		"disable-sso-required": RoleOperator,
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

func TestTelemetryConfigDefaultsOverridesAndRedaction(t *testing.T) {
	dsn := "postgres://ones:unit-fixture-pass@127.0.0.1:5432/ones_test?sslmode=disable"

	// Default configuration must be disabled / safe noop.
	defCfg, err := Load(RoleServe, envFromMap(map[string]string{"ONES_DATABASE_URL": dsn}))
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if defCfg.Telemetry.Enabled || defCfg.Telemetry.ServiceName != "ones" ||
		defCfg.Telemetry.MetricInterval != 30*time.Second || defCfg.Telemetry.SampleRatio != 1.0 ||
		defCfg.Telemetry.SlowQueryThreshold != 200*time.Millisecond {
		t.Fatalf("unexpected default telemetry config: %+v", defCfg.Telemetry)
	}

	headerSecret := "bearer-otel-fixture-header-val"
	urlSecret := "otel-url-fixture-pass"
	cfg, err := Load(RoleServe, envFromMap(map[string]string{
		"ONES_DATABASE_URL":                        dsn,
		"ONES_OTEL_ENABLED":                        "true",
		"ONES_OTEL_SERVICE_NAME":                   "ones-api",
		"ONES_OTEL_EXPORTER_OTLP_ENDPOINT":         "http://otel:" + urlSecret + "@127.0.0.1:4318?token=" + urlSecret,
		"ONES_OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":  "http://127.0.0.1:4318/v1/traces",
		"ONES_OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "http://otel:" + urlSecret + "@127.0.0.1:4318/v1/metrics?api_key=" + urlSecret,
		"ONES_OTEL_EXPORTER_OTLP_HEADERS":          "authorization=" + headerSecret,
		"ONES_OTEL_INSECURE":                       "1",
		"ONES_OTEL_METRIC_INTERVAL":                "15s",
		"ONES_OTEL_SAMPLE_RATIO":                   "0.25",
		"ONES_DB_SLOW_QUERY_THRESHOLD":             "150ms",
	}))
	if err != nil {
		t.Fatalf("Load telemetry overrides failed: %v", err)
	}
	if !cfg.Telemetry.Enabled || cfg.Telemetry.ServiceName != "ones-api" || !cfg.Telemetry.Insecure ||
		cfg.Telemetry.MetricInterval != 15*time.Second || cfg.Telemetry.SampleRatio != 0.25 ||
		cfg.Telemetry.SlowQueryThreshold != 150*time.Millisecond {
		t.Fatalf("unexpected telemetry overrides: %+v", cfg.Telemetry)
	}
	if got := cfg.Telemetry.RedactedMetricsEndpoint(); got != "http://127.0.0.1:4318/v1/metrics" {
		t.Fatalf("RedactedMetricsEndpoint = %q, want http://127.0.0.1:4318/v1/metrics", got)
	}

	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).LogAttrs(t.Context(), slog.LevelInfo, "startup", cfg.LogAttrs()...)
	jsonBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	for _, out := range []string{logBuf.String(), string(jsonBytes), fmt.Sprintf("%+v %#v", cfg.Telemetry, cfg.Telemetry)} {
		if strings.Contains(out, headerSecret) {
			t.Fatalf("telemetry header secret leaked in output: %s", out)
		}
	}
	if strings.Contains(logBuf.String(), urlSecret) {
		t.Fatalf("telemetry URL secret leaked in LogAttrs: %s", logBuf.String())
	}

	// Invalid telemetry settings must be rejected without echoing secrets.
	badHeaderSecret := "invalid-header-secret-without-equals"
	for _, tc := range []struct {
		envVar string
		value  string
	}{
		{"ONES_OTEL_ENABLED", "maybe"},
		{"ONES_OTEL_INSECURE", "yes"},
		{"ONES_OTEL_EXPORTER_OTLP_ENDPOINT", "ftp://collector:4318"},
		{"ONES_OTEL_EXPORTER_OTLP_HEADERS", badHeaderSecret},
		{"ONES_OTEL_METRIC_INTERVAL", "0s"},
		{"ONES_OTEL_SAMPLE_RATIO", "1.5"},
		{"ONES_OTEL_SAMPLE_RATIO", "NaN"},
		{"ONES_DB_SLOW_QUERY_THRESHOLD", "-5ms"},
	} {
		_, err := Load(RoleServe, envFromMap(map[string]string{
			"ONES_DATABASE_URL": dsn,
			tc.envVar:           tc.value,
		}))
		var valErr *ValidationError
		if !errors.As(err, &valErr) || !strings.Contains(err.Error(), tc.envVar) {
			t.Errorf("%s=%q expected ValidationError mentioning %s, got %v", tc.envVar, tc.value, tc.envVar, err)
		}
		if tc.envVar == "ONES_OTEL_EXPORTER_OTLP_HEADERS" && strings.Contains(err.Error(), badHeaderSecret) {
			t.Errorf("validation error echoed raw header secret: %v", err)
		}
	}
}

func TestMailAndIdentityKeyDeliverEventsConfig(t *testing.T) {
	dsn := "postgres://ones:unit-fixture-pass@127.0.0.1:5432/ones_test?sslmode=disable"
	webhookKey := validTestWebhookKey()
	identityKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5b}, 32))
	smtpPass := "smtp-secret-fixture-value"

	// Without SMTP settings, deliver-events loads cleanly with mail disabled.
	idleCfg, err := Load(RoleDeliverEvents, envFromMap(map[string]string{
		"ONES_DATABASE_URL":        dsn,
		"ONES_WEBHOOK_SIGNING_KEY": webhookKey,
	}))
	if err != nil {
		t.Fatalf("Load(deliver-events idle) failed: %v", err)
	}
	if idleCfg.Mail.Configured() || !idleCfg.SingleSignOn.Key.IsEmpty() {
		t.Fatalf("expected idle mail config, got mail=%+v keyEmpty=%t", idleCfg.Mail, idleCfg.SingleSignOn.Key.IsEmpty())
	}

	// With SMTP and identity key configured, secrets stay redacted everywhere.
	cfg, err := Load(RoleDeliverEvents, envFromMap(map[string]string{
		"ONES_DATABASE_URL":        dsn,
		"ONES_WEBHOOK_SIGNING_KEY": webhookKey,
		"ONES_IDENTITY_KEY":        identityKey,
		"ONES_SMTP_ADDR":           "mail.example.test:587",
		"ONES_SMTP_USER":           "mailer",
		"ONES_SMTP_PASSWORD":       smtpPass,
		"ONES_MAIL_FROM":           "Aster <no-reply@example.test>",
	}))
	if err != nil {
		t.Fatalf("Load(deliver-events smtp) failed: %v", err)
	}
	if !cfg.Mail.Configured() || cfg.Mail.SMTPAddr != "mail.example.test:587" ||
		cfg.Mail.SMTPUser != "mailer" || cfg.Mail.SMTPPassword.Value() != smtpPass ||
		cfg.Mail.From != "Aster <no-reply@example.test>" || cfg.SingleSignOn.Key.Len() != 32 {
		t.Fatalf("unexpected mail config: %+v", cfg.Mail)
	}

	formatted := fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg)
	jsonBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).LogAttrs(t.Context(), slog.LevelInfo, "startup", cfg.LogAttrs()...)
	for _, out := range []string{formatted, string(jsonBytes), logBuf.String()} {
		for _, secret := range []string{smtpPass, identityKey} {
			if strings.Contains(out, secret) {
				t.Fatalf("output leaked secret %q: %s", secret, out)
			}
		}
	}

	cases := []struct {
		name    string
		env     map[string]string
		wantVar string
	}{
		{
			name: "smtp without identity key",
			env: map[string]string{
				"ONES_SMTP_ADDR": "127.0.0.1:1025",
				"ONES_MAIL_FROM": "no-reply@example.test",
			},
			wantVar: "ONES_IDENTITY_KEY",
		},
		{
			name: "smtp without mail from",
			env: map[string]string{
				"ONES_IDENTITY_KEY": identityKey,
				"ONES_SMTP_ADDR":    "127.0.0.1:1025",
			},
			wantVar: "ONES_MAIL_FROM",
		},
		{
			name: "mail from with line break",
			env: map[string]string{
				"ONES_IDENTITY_KEY": identityKey,
				"ONES_SMTP_ADDR":    "127.0.0.1:1025",
				"ONES_MAIL_FROM":    "no-reply@example.test\r\nBcc: x@example.test",
			},
			wantVar: "ONES_MAIL_FROM",
		},
		{
			name: "invalid smtp addr",
			env: map[string]string{
				"ONES_IDENTITY_KEY": identityKey,
				"ONES_SMTP_ADDR":    "mail.example.test",
				"ONES_MAIL_FROM":    "no-reply@example.test",
			},
			wantVar: "ONES_SMTP_ADDR",
		},
		{
			name: "password without user",
			env: map[string]string{
				"ONES_IDENTITY_KEY":  identityKey,
				"ONES_SMTP_ADDR":     "127.0.0.1:1025",
				"ONES_MAIL_FROM":     "no-reply@example.test",
				"ONES_SMTP_PASSWORD": smtpPass,
			},
			wantVar: "ONES_SMTP_USER",
		},
		{
			name: "user without password",
			env: map[string]string{
				"ONES_IDENTITY_KEY": identityKey,
				"ONES_SMTP_ADDR":    "127.0.0.1:1025",
				"ONES_MAIL_FROM":    "no-reply@example.test",
				"ONES_SMTP_USER":    "mailer",
			},
			wantVar: "ONES_SMTP_PASSWORD",
		},
		{
			name: "from without smtp addr",
			env: map[string]string{
				"ONES_MAIL_FROM": "no-reply@example.test",
			},
			wantVar: "ONES_SMTP_ADDR",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"ONES_DATABASE_URL":        dsn,
				"ONES_WEBHOOK_SIGNING_KEY": webhookKey,
			}
			for k, v := range tc.env {
				env[k] = v
			}
			_, err := Load(RoleDeliverEvents, envFromMap(env))
			var valErr *ValidationError
			if !errors.As(err, &valErr) || !strings.Contains(err.Error(), tc.wantVar) {
				t.Fatalf("got %v, want ValidationError mentioning %s", err, tc.wantVar)
			}
			if strings.Contains(err.Error(), smtpPass) {
				t.Fatalf("validation error leaked SMTP password: %v", err)
			}
		})
	}
}
