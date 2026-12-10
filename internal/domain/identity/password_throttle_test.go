package identity

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/platform/errs"
)

func TestPasswordHashSemaphoreBoundsConcurrencyAndHonorsContext(t *testing.T) {
	passwordHashGateMu.Lock()
	origGate := passwordHashGate
	origWait := passwordHashWaitLimit
	passwordHashGate = make(chan struct{}, 1)
	passwordHashWaitLimit = 40 * time.Millisecond
	passwordHashGateMu.Unlock()
	t.Cleanup(func() {
		passwordHashGateMu.Lock()
		passwordHashGate = origGate
		passwordHashWaitLimit = origWait
		passwordHashGateMu.Unlock()
	})

	release, err := acquirePasswordHashSlot(t.Context())
	if err != nil {
		t.Fatalf("acquire initial slot: %v", err)
	}
	defer release()

	// Saturated gate returns 429 auth_busy after bounded wait.
	_, err = acquirePasswordHashSlot(t.Context())
	pub, ok := errs.As(err)
	if !ok || pub.Status != http.StatusTooManyRequests || pub.Code != "auth_busy" {
		t.Fatalf("expected 429 auth_busy when hash semaphore is saturated, got %v", err)
	}

	// Canceled context exits immediately without waiting.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := acquirePasswordHashSlot(ctx); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestLoginAttemptThrottleMatchesLockoutSchedule(t *testing.T) {
	throttle := newLoginAttemptThrottle()
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	const login = "absent@example.test"

	for i := range 4 {
		throttle.recordFailure(login, now)
		if throttle.isLocked(login, now) {
			t.Fatalf("locked too early after %d failures", i+1)
		}
	}
	// Fifth failure activates a 1-minute lockout.
	throttle.recordFailure(login, now)
	if !throttle.isLocked(login, now.Add(30*time.Second)) {
		t.Fatal("expected lockout after 5 consecutive failures")
	}
	if throttle.isLocked(login, now.Add(61*time.Second)) {
		t.Fatal("expected first lockout to expire after 1 minute")
	}
	throttle.clear(login)
	if throttle.isLocked(login, now) {
		t.Fatal("clear did not reset throttle state")
	}
}
