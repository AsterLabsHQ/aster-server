package cli

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/log"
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

func TestRunnerLogsConfigurationFailureBeforeCreatingApplication(t *testing.T) {
	previous := log.Default()
	t.Cleanup(func() { log.SetDefault(previous) })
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
