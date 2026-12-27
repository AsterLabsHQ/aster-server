package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kerr"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

func TestKratosLoggerIncludesContextAndRedactsCredentials(t *testing.T) {
	var output bytes.Buffer
	logger := NewLogger(&output)
	ctx := log.ContextWithAttrs(t.Context(), slog.String("request_id", "request-test"))
	logger.With("component", "api").InfoContext(ctx, "request", slog.Group("credentials", slog.String("password", "not-logged")), slog.String("token", "not-logged"))
	var record struct {
		Service     string
		Component   string
		RequestID   string `json:"request_id"`
		Token       string
		Credentials struct{ Password string }
	}
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.Service != "ones" || record.Component != "api" || record.RequestID != "request-test" {
		t.Fatalf("missing service, component or request context in %s", output.String())
	}
	if record.Token != "***" || record.Credentials.Password != "***" || strings.Contains(output.String(), "not-logged") {
		t.Fatal("raw credential in process log")
	}
}

func TestLogProcessFailureRedactsCause(t *testing.T) {
	logtest.PreserveDefault(t)
	var output bytes.Buffer
	log.SetDefault(NewLogger(&output))
	for _, trial := range []struct {
		cause error
		code  string
	}{
		{&pgconn.PgError{Code: "23505", TableName: "users", Message: "hidden-driver-message"}, "postgres"},
		{errors.New("hidden-message"), "unexpected"},
		{context.DeadlineExceeded, "timeout"},
		{context.Canceled, "cancelled"},
		{worker.ErrDrainTimeout, "worker_drain_timeout"},
		{schema.RuntimeSchemaMismatch, "runtime_schema_not_ready"},
		{kerr.UnknownTopicOrPartition, "kafka"},
	} {
		output.Reset()
		logProcessFailure(processFailure{operation: "migrate", cause: fmt.Errorf("hidden-wrapper: %w", trial.cause)})
		var entry map[string]any
		if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["error_code"] != trial.code || entry["error_type"] != "*fmt.wrapError" ||
			entry["error_chain"] == nil || strings.Contains(output.String(), "hidden-") {
			t.Fatalf("unexpected process failure log: %s", &output)
		}
		if trial.code == "postgres" && (entry["pg_table"] != "users" || entry["sqlstate"] != "23505" ||
			strings.Count(output.String(), `"sqlstate"`) != 1) {
			t.Fatalf("expected table and one SQLSTATE: %s", &output)
		}
		if trial.code == "runtime_schema_not_ready" && entry["reason"] != "baseline_mismatch" ||
			trial.code == "kafka" && entry["kafka_error_code"] != float64(kerr.UnknownTopicOrPartition.Code) {
			t.Fatalf("classified failure lost its own fields: %s", &output)
		}
		if (trial.code == "timeout" || trial.code == "cancelled") && entry["error_class"] != trial.code {
			t.Fatalf("classified failure lost its diagnostics: %s", &output)
		}
	}
}

func TestRunnerLogsConfigurationFailureBeforeCreatingApplication(t *testing.T) {
	logtest.PreserveDefault(t)
	var output bytes.Buffer
	logger := NewLogger(&output)
	runner := NewRunner(logger, nil)
	if got := runner.Run([]string{"invalid-command"}); got != 1 {
		t.Fatalf("exit code %d", got)
	}
	if log.Default() != logger || slog.Default() != logger {
		t.Fatal("framework and application loggers differ")
	}
	var record struct {
		Event   string
		Service string
		Code    string `json:"error_code"`
	}
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.Event != "process.failed" || record.Service != "ones" || record.Code != "invalid_configuration" {
		t.Fatalf("unexpected process failure log: %+v", record)
	}
}
