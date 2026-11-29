package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestWorkflowJobsCommandIgnoresServeMode(t *testing.T) {
	t.Setenv("ONES_WORKFLOW_JOBS", "disabled")
	t.Setenv("ONES_DATABASE_URL", "")
	if err := run(nil); err == nil || !strings.Contains(err.Error(), "ONES_WORKFLOW_JOBS") {
		t.Fatalf("default serve should reject the job mode before connecting, got %v", err)
	}
	for _, command := range []string{"run-workflow-jobs", "deliver-events", "run-automation", "run-space-template-sync"} {
		if err := run([]string{command}); err == nil || !strings.Contains(err.Error(), "ONES_DATABASE_URL") {
			t.Errorf("%s should reach database configuration, got %v", command, err)
		}
	}
}

func TestMigrationTimeoutSetting(t *testing.T) {
	for value, want := range map[string]time.Duration{"": 30 * time.Second, "2m15s": 2*time.Minute + 15*time.Second} {
		got, err := parseMigrationTimeout(value)
		if err != nil || got != want {
			t.Fatalf("parseMigrationTimeout(%q) = %v, %v, want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"0s", "-1s", "15"} {
		if _, err := parseMigrationTimeout(value); err == nil {
			t.Errorf("accepted invalid migration timeout %q", value)
		}
	}

	t.Setenv("ONES_DATABASE_URL", "")
	t.Setenv("ONES_WORKFLOW_JOBS", "external")
	t.Setenv("ONES_MIGRATION_TIMEOUT", "0s")
	if err := run([]string{"migrate"}); err == nil || !strings.Contains(err.Error(), "ONES_MIGRATION_TIMEOUT") {
		t.Fatalf("migrate should reject its invalid setting before connecting, got %v", err)
	}
	for _, command := range []string{"serve", "run-workflow-jobs"} {
		if err := run([]string{command}); err == nil || !strings.Contains(err.Error(), "ONES_DATABASE_URL") {
			t.Errorf("%s should ignore migration configuration, got %v", command, err)
		}
	}
}

func TestRuntimeSchemaCommandScope(t *testing.T) {
	for _, command := range []string{"serve", "run-workflow-jobs", "deliver-events", "run-automation", "run-space-template-sync", "relay-events", "project-events"} {
		if !requiresRuntimeSchema(command) {
			t.Errorf("%s should check the runtime schema before starting", command)
		}
	}
	for _, command := range []string{"migrate", "create-tenant", "issue-password-setup", "seed-demo", "grant-tenant-admin", "bind-member-oidc", "inspect-event-pipeline"} {
		if requiresRuntimeSchema(command) {
			t.Errorf("%s should remain available to prepare or diagnose the database", command)
		}
	}
}

func TestRuntimeSchemaProcessLog(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))

	logProcessFailure(processFailure{
		operation: "check_runtime_schema",
		cause:     fmt.Errorf("private connection detail: %w", store.RuntimeSchemaBehind),
	})
	var event map[string]any
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["event"] != "process.failed" || event["operation"] != "check_runtime_schema" || event["error_code"] != "runtime_schema_not_ready" ||
		event["reason"] != "behind" || strings.Contains(output.String(), "private connection detail") {
		t.Fatalf("incorrect or unsafe readiness log: %s", &output)
	}
}

func TestRetiredRecordIdentityCommands(t *testing.T) {
	t.Setenv("ONES_DATABASE_URL", "")
	for _, command := range []string{"inspect-record-ids", "backfill-record-ids", "backfill-record-refs", "bootstrap-local"} {
		if err := run([]string{command}); err == nil || !strings.HasPrefix(err.Error(), "usage: ones") {
			t.Errorf("retired command %s should be rejected before database configuration, got %v", command, err)
		}
	}
}
