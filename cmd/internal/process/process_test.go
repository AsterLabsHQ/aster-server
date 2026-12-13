package process

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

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
