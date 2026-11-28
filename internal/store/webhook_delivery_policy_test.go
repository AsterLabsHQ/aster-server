package store

import (
	"testing"
	"time"
)

func TestWebhookDeliveryIdentity(t *testing.T) {
	const want = "82e96fff-f233-5c11-874c-0e70e4edf522"
	if got := webhookDeliveryID("tenant-a", "sub-a", "event-a"); got != want {
		t.Fatalf("delivery identity changed: got %q, want %q", got, want)
	}
	for _, other := range []string{
		webhookDeliveryID("tenant-b", "sub-a", "event-a"),
		webhookDeliveryID("tenant-a", "sub-b", "event-a"),
		webhookDeliveryID("tenant-a", "sub-a", "event-b"),
	} {
		if other == want {
			t.Fatal("different delivery scopes shared an identity")
		}
	}
}

func TestWebhookRetryPolicy(t *testing.T) {
	now := time.Date(2026, time.November, 25, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		result     WebhookDeliveryResult
		remaining  time.Duration
		attempts   int
		wantStatus string
		wantReason string
		minDelay   time.Duration
		maxDelay   time.Duration
	}{
		{"rate limit with overlong Retry-After", WebhookDeliveryResult{StatusCode: 429, RetryAfter: 24 * time.Hour}, 2 * time.Hour, 1, "retrying", "http_status", time.Hour, time.Hour},
		{"rate limit preserves receiver minimum", WebhookDeliveryResult{StatusCode: 429, RetryAfter: 35 * time.Second}, 24 * time.Hour, 1, "retrying", "http_status", 35 * time.Second, 42 * time.Second},
		{"transient result beyond deadline", WebhookDeliveryResult{StatusCode: 503}, 29 * time.Second, 1, "failed", "retry_window_exhausted", 0, 0},
		{"jitter trimmed to deadline", WebhookDeliveryResult{StatusCode: 503}, 31 * time.Second, 1, "retrying", "http_status", 30 * time.Second, 31*time.Second - time.Microsecond},
		{"network backoff", WebhookDeliveryResult{FailureReason: "network_error"}, 24 * time.Hour, 2, "retrying", "network_error", time.Minute, 72 * time.Second},
		{"backoff saturation keeps jitter below the cap", WebhookDeliveryResult{StatusCode: 503}, 24 * time.Hour, 99, "retrying", "http_status", 50 * time.Minute, time.Hour},
		{"terminal receiver status", WebhookDeliveryResult{StatusCode: 410, RetryAfter: time.Minute}, 24 * time.Hour, 1, "failed", "http_status", 0, 0},
		{"untrusted error detail", WebhookDeliveryResult{FailureReason: "a response body that must not be persisted"}, 24 * time.Hour, 1, "failed", "delivery_error", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, reason, next := webhookOutcome(tc.result, true, now, now.Add(tc.remaining), tc.attempts)
			if status != tc.wantStatus || reason != tc.wantReason {
				t.Fatalf("got %s/%s, want %s/%s", status, reason, tc.wantStatus, tc.wantReason)
			}
			if tc.minDelay == 0 && next != nil || tc.minDelay != 0 && (next == nil || next.Sub(now) < tc.minDelay || next.Sub(now) > tc.maxDelay) {
				t.Fatalf("got retry at %v, want delay in [%s, %s]", next, tc.minDelay, tc.maxDelay)
			}
		})
	}
	t.Run("identical Retry-After spreads neighboring deliveries", func(t *testing.T) {
		result := WebhookDeliveryResult{StatusCode: 429, RetryAfter: 35 * time.Second}
		times := make(map[time.Time]struct{})
		for range 8 {
			status, _, next := webhookOutcome(result, true, now, now.Add(time.Hour), 1)
			if status != "retrying" || next == nil {
				t.Fatalf("expected another eligible retry, got %s at %v", status, next)
			}
			times[*next] = struct{}{}
		}
		if len(times) < 2 {
			t.Fatal("identical Retry-After values synchronized every retry")
		}
	})
}
