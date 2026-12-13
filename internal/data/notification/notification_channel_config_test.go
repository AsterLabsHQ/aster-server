package notification

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
)

func TestNotificationChannelConfigRejectsInvalidKeyAndLink(t *testing.T) {
	const validURL = "https://workspace.example/projects/{projectId}/items/{workItemId}"
	if _, err := NewChannelConfig([]byte{1}, validURL); err == nil {
		t.Fatal("accepted a short signing key")
	}
	for _, pattern := range []string{
		"http://workspace.example/projects/{projectId}/items/{workItemId}",
		"https://workspace.example/projects/{projectId}/items",
		"https://{projectId}.example/items/{workItemId}",
		"https://workspace.example/{projectId}/{workItemId}/{workItemId}",
	} {
		t.Run(pattern, func(t *testing.T) {
			if _, err := NewChannelConfig(bytes.Repeat([]byte{7}, 32), pattern); err == nil {
				t.Fatal("accepted an invalid URL template")
			}
		})
	}
	if _, err := NewChannelConfig(nil, ""); err != nil {
		t.Fatalf("enqueue-only configuration failed: %v", err)
	}
	if _, err := NewChannelConfig(bytes.Repeat([]byte{7}, 32), " "+validURL+" "); err != nil {
		t.Fatalf("valid configuration failed: %v", err)
	}
}

func TestNotificationChannelCredentialsBindCiphertextToScope(t *testing.T) {
	config, err := NewChannelConfig(bytes.Repeat([]byte{7}, 32), "")
	if err != nil {
		t.Fatal(err)
	}
	scope := notificationChannelScope{tenantID: "tenant", spaceID: "space", channelID: "channel"}
	const endpoint = "https://receiver.example.test/private-path"
	ciphertext, err := config.seal(scope, "endpoint", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), "private-path") {
		t.Fatal("endpoint credential appeared in ciphertext")
	}
	plaintext, err := config.open(scope, "endpoint", ciphertext)
	if err != nil || string(plaintext) != endpoint {
		t.Fatalf("matching scope did not open ciphertext: %v", err)
	}
	other := scope
	other.channelID = "other"
	if _, err := config.open(other, "endpoint", ciphertext); err == nil {
		t.Fatal("ciphertext could be moved to a second channel")
	}
	if _, err := config.open(scope, "feishu-signing", ciphertext); err == nil {
		t.Fatal("endpoint ciphertext could be reused as a signing secret")
	}
}

func TestNotificationChannelDeliveryOutcome(t *testing.T) {
	now := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name         string
		result       webhookbiz.DeliveryResult
		attempt      int
		window       time.Duration
		status       string
		reason       string
		minimumDelay time.Duration
	}{
		{name: "accepted", result: webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}, status: "delivered"},
		{name: "provider rejection", result: webhookbiz.DeliveryResult{StatusCode: http.StatusOK, FailureReason: "provider_rejected"}, status: "failed", reason: "provider_rejected"},
		{name: "provider rate limit", result: webhookbiz.DeliveryResult{StatusCode: http.StatusOK, FailureReason: "provider_rate_limited", RetryAfter: 3 * time.Minute}, window: time.Hour, status: "retrying", reason: "provider_rate_limited", minimumDelay: 3 * time.Minute},
		{name: "expired window", result: webhookbiz.DeliveryResult{StatusCode: http.StatusServiceUnavailable}, window: time.Second, status: "failed", reason: "retry_window_exhausted"},
		{name: "maximum attempts", result: webhookbiz.DeliveryResult{StatusCode: http.StatusTooManyRequests}, attempt: maxNotificationChannelAttempts, window: 24 * time.Hour, status: "failed", reason: "retry_limit_reached"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			deadline := now.Add(test.window)
			job := notificationChannelDeliveryLease{attemptCount: max(test.attempt, 1), deadline: deadline}
			status, reason, next := notificationChannelOutcome(test.result, job, now)
			if status != test.status || reason != test.reason {
				t.Fatalf("outcome = %q/%q, want %q/%q", status, reason, test.status, test.reason)
			}
			if test.minimumDelay == 0 {
				if next != nil {
					t.Fatalf("terminal delivery scheduled a retry at %v", next)
				}
			} else if next == nil || next.Before(now.Add(test.minimumDelay)) || !next.Before(deadline) {
				t.Fatalf("retry at %v outside Retry-After and deadline bounds", next)
			}
		})
	}
}
