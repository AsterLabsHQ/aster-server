package webhook

import (
	"math/rand/v2"
	"time"
)

type DeliveryResult struct {
	StatusCode    int
	FailureReason string
	RetryAfter    time.Duration
}

// The transport must complete its request within this lease. Stale completions cannot modify a re-leased delivery.
const DeliveryLeaseDuration = 60 * time.Second

// DeliveryOutcome computes the final state or next attempt for an outbound delivery.
func DeliveryOutcome(result DeliveryResult, authorized bool, now, deadline time.Time, attempts int) (status, reason string, next *time.Time) {
	if !authorized {
		return "canceled", "authorization_revoked", nil
	}
	if result.StatusCode >= 200 && result.StatusCode < 300 {
		return "delivered", "", nil
	}
	reason, retry := webhookFailure(result)
	if !retry {
		return "failed", reason, nil
	}
	const maxDelay = time.Hour
	base := min(50*time.Minute, (30*time.Second)<<min(max(0, attempts-1), 7))
	delay := max(base, min(result.RetryAfter, maxDelay))
	remaining := deadline.Sub(now)
	if delay >= remaining {
		return "failed", "retry_window_exhausted", nil
	}
	// Spread retries that share a backoff or Retry-After. Leave room for the
	// database's microsecond timestamp precision at the end of the retry window.
	spread := max(0, min(delay/5, maxDelay-delay, remaining-delay-time.Microsecond))
	retryAt := now.Add(delay + time.Duration(rand.Int64N(int64(spread)+1)))
	return "retrying", reason, &retryAt
}

func webhookFailure(result DeliveryResult) (reason string, retry bool) {
	if result.StatusCode >= 100 && result.StatusCode <= 599 {
		return "http_status", result.StatusCode == 429 || result.StatusCode >= 500
	}
	switch result.FailureReason {
	case "", "network_error":
		return "network_error", true
	case "timeout":
		return "timeout", true
	case "unsafe_endpoint", "signing_unavailable", "delivery_error":
		return result.FailureReason, false
	default:
		return "delivery_error", false
	}
}
