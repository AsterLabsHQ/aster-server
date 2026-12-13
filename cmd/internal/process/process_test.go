package process

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/log"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

func TestTelemetryShutdownFailure(t *testing.T) {
	logtest.PreserveDefault(t)
	var output bytes.Buffer
	log.SetDefault(NewLogger(&output))
	stop := telemetryCleanup(func(context.Context) error {
		return fmt.Errorf("hidden-exporter: %w", context.DeadlineExceeded)
	})
	stop()

	var entry map[string]any
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["event"] != "telemetry.shutdown_failed" || entry["level"] != "WARN" ||
		entry["error_type"] != "*fmt.wrapError" || entry["error_class"] != "timeout" ||
		strings.Contains(output.String(), "hidden-exporter") {
		t.Fatalf("unexpected telemetry shutdown warning: %s", &output)
	}
}

func TestLogHTTPFailure(t *testing.T) {
	var output bytes.Buffer
	err := fmt.Errorf("hidden-upstream: %w", context.DeadlineExceeded)
	logHTTPFailure(NewLogger(&output), conf.RoleBusinessGateway, "HTTP service stopped", err)
	var entry map[string]any
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["level"] != "ERROR" || entry["msg"] != "HTTP service stopped" || entry["role"] != string(conf.RoleBusinessGateway) ||
		entry["error_type"] != "*fmt.wrapError" || entry["error_class"] != "timeout" ||
		entry["error_chain"] != "*fmt.wrapError -> context.deadlineExceededError" ||
		strings.Count(output.String(), `"error_type"`) != 1 || strings.Contains(output.String(), "hidden-") {
		t.Fatalf("unexpected HTTP process failure: %s", &output)
	}
}
