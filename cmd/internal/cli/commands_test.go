package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

func TestWorkflowJobsCommandIgnoresServeMode(t *testing.T) {
	t.Setenv("ONES_WORKFLOW_JOBS", "disabled")
	t.Setenv("ONES_DATABASE_URL", "")
	if err := NewRunner(slog.Default(), nil).run(nil); err == nil || !strings.Contains(err.Error(), "ONES_WORKFLOW_JOBS") {
		t.Fatalf("default serve should reject the job mode before connecting, got %v", err)
	}
	for _, command := range []string{"run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation"} {
		if err := NewRunner(slog.Default(), nil).run([]string{command}); err == nil || !strings.Contains(err.Error(), "ONES_DATABASE_URL") {
			t.Errorf("%s should reach database configuration, got %v", command, err)
		}
	}
}

func TestLegacyQueueHandoffRejectsUnknownNames(t *testing.T) {
	if err := validateDisabledQueues([]string{"file_verify", "record_import_expiry", "media_cleanup", "automation_dwell", "webhook_delivery"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONES_DATABASE_URL", "postgres://localhost:1/ones_test")
	t.Setenv("ONES_WORKER_DISABLED_QUEUES", "workflow_upgrade,private_typo")
	err := NewRunner(slog.Default(), nil).run([]string{"run-workflow-jobs"})
	if err == nil || !strings.Contains(err.Error(), "ONES_WORKER_DISABLED_QUEUES") || strings.Contains(err.Error(), "private_typo") {
		t.Fatalf("expected redacted queue validation failure before connecting, got %v", err)
	}
}

func TestMigrationTimeoutSetting(t *testing.T) {
	for value, want := range map[string]time.Duration{"": 30 * time.Second, "2m15s": 2*time.Minute + 15*time.Second} {
		got, err := conf.ParseMigrationTimeout(value)
		if err != nil || got != want {
			t.Fatalf("ParseMigrationTimeout(%q) = %v, %v, want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"0s", "-1s", "15"} {
		if _, err := conf.ParseMigrationTimeout(value); err == nil {
			t.Errorf("accepted invalid migration timeout %q", value)
		}
	}

	t.Setenv("ONES_DATABASE_URL", "")
	t.Setenv("ONES_WORKFLOW_JOBS", "external")
	t.Setenv("ONES_MIGRATION_TIMEOUT", "0s")
	if err := NewRunner(slog.Default(), nil).run([]string{"migrate"}); err == nil || !strings.Contains(err.Error(), "ONES_MIGRATION_TIMEOUT") {
		t.Fatalf("migrate should reject its invalid setting before connecting, got %v", err)
	}
	for _, command := range []string{"serve", "run-workflow-jobs"} {
		if err := NewRunner(slog.Default(), nil).run([]string{command}); err == nil || !strings.Contains(err.Error(), "ONES_DATABASE_URL") {
			t.Errorf("%s should ignore migration configuration, got %v", command, err)
		}
	}
}

func TestServeRejectsInvalidHTTPTimeoutAndPoolBeforeConnecting(t *testing.T) {
	t.Setenv("ONES_DATABASE_URL", "")
	t.Setenv("ONES_HTTP_TIMEOUT", "0s")
	if err := NewRunner(slog.Default(), nil).run([]string{"serve"}); err == nil || !strings.Contains(err.Error(), "ONES_HTTP_TIMEOUT") {
		t.Fatalf("serve should reject invalid ONES_HTTP_TIMEOUT before connecting, got %v", err)
	}

	t.Setenv("ONES_HTTP_TIMEOUT", "15s")
	t.Setenv("ONES_DB_MAX_OPEN_CONNS", "0")
	if err := NewRunner(slog.Default(), nil).run([]string{"serve"}); err == nil || !strings.Contains(err.Error(), "ONES_DB_MAX_OPEN_CONNS") {
		t.Fatalf("serve should reject invalid ONES_DB_MAX_OPEN_CONNS before connecting, got %v", err)
	}
}

func TestConfigValidationProcessLogIsSecretSafe(t *testing.T) {
	var output bytes.Buffer
	logtest.PreserveDefault(t)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))

	rawBadKey := "fixture-invalid-signing-key-should-not-log"
	_, err := conf.Load(conf.RoleDeliverEvents, func(k string) string {
		if k == "ONES_WEBHOOK_SIGNING_KEY" {
			return rawBadKey
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected deliver-events config validation error")
	}
	logProcessFailure(processFailure{operation: "deliver-events", cause: err})

	var event map[string]any
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["event"] != "process.failed" || event["error_code"] != "invalid_configuration" || event["role"] != "deliver-events" {
		t.Fatalf("unexpected validation failure log: %s", &output)
	}
	if strings.Contains(output.String(), rawBadKey) {
		t.Fatalf("validation failure log leaked raw secret: %s", &output)
	}
}

func TestRuntimeSchemaCommandScope(t *testing.T) {
	for _, command := range []string{"serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "relay-messages", "project-events"} {
		if !requiresRuntimeSchema(command) {
			t.Errorf("%s should check the runtime schema before starting", command)
		}
	}
	for _, command := range []string{"migrate", "create-tenant", "issue-password-setup", "seed-demo", "create-platform-admin", "set-account-contact", "disable-sso-required", "import-holidays", "inspect-event-pipeline"} {
		if requiresRuntimeSchema(command) {
			t.Errorf("%s should remain available to prepare or diagnose the database", command)
		}
	}
}

func TestRuntimeSchemaProcessLog(t *testing.T) {
	var output bytes.Buffer
	logtest.PreserveDefault(t)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))

	logProcessFailure(processFailure{
		operation: "check_runtime_schema",
		cause:     fmt.Errorf("private connection detail: %w", schema.RuntimeSchemaBehind),
	})
	var event map[string]any
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["event"] != "process.failed" || event["operation"] != "check_runtime_schema" || event["error_code"] != "runtime_schema_not_ready" ||
		event["reason"] != "behind" || event["hint"] != schema.RuntimeSchemaBehind.StartupHint() ||
		strings.Contains(output.String(), "private connection detail") {
		t.Fatalf("incorrect or unsafe readiness log: %s", &output)
	}
}

func TestRetiredRecordIdentityCommands(t *testing.T) {
	t.Setenv("ONES_DATABASE_URL", "")
	for _, command := range []string{"inspect-record-ids", "backfill-record-ids", "backfill-record-refs", "bootstrap-local"} {
		if err := NewRunner(slog.Default(), nil).run([]string{command}); err == nil || !strings.HasPrefix(err.Error(), "usage: ones") {
			t.Errorf("retired command %s should be rejected before database configuration, got %v", command, err)
		}
	}
}

func TestMigrationRecoveryArgument(t *testing.T) {
	for _, arg := range []string{"--recover=0", "--recover=-1", "--recover=10000", "--recover", "--recover=abc", "2", "--confirm-index-oid=42"} {
		if _, err := parseCommand([]string{"migrate", arg}); err == nil {
			t.Errorf("accepted %q", arg)
		}
	}
	cmd, err := parseCommand([]string{"migrate", "--recover=0003"})
	if err != nil || cmd.recovery != 3 {
		t.Fatalf("recovery=%d err=%v", cmd.recovery, err)
	}
	for _, arg := range []string{"--confirm-index-oid=0", "--confirm-index-oid=-1", "--confirm-index-oid=4294967296", "--recover=3", "--confirm-index-oid"} {
		if _, err := parseCommand([]string{"migrate", "--recover=3", arg}); err == nil {
			t.Errorf("accepted %q", arg)
		}
	}
	cmd, err = parseCommand([]string{"migrate", "--recover=0003", "--confirm-index-oid=4294967295"})
	if err != nil || cmd.recovery != 3 || cmd.confirmedOID != 4294967295 {
		t.Fatalf("recovery=%d oid=%d err=%v", cmd.recovery, cmd.confirmedOID, err)
	}
}

func TestDisableSSORequiredCommandParsing(t *testing.T) {
	if _, err := parseCommand([]string{"disable-sso-required"}); err == nil {
		t.Fatal("accepted disable-sso-required without tenant")
	}
	if _, err := parseCommand([]string{"disable-sso-required", "org-a", "extra"}); err == nil {
		t.Fatal("accepted disable-sso-required with extra arguments")
	}
	cmd, err := parseCommand([]string{"disable-sso-required", "acme"})
	if err != nil || cmd.name != "disable-sso-required" || cmd.role != conf.RoleOperator || len(cmd.args) != 2 || cmd.args[1] != "acme" {
		t.Fatalf("unexpected disable-sso-required parse result: %+v, err=%v", cmd, err)
	}
}
