package identity

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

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

	// Dummy verification must not initialize its hash outside the shared gate.
	originalDummy := dummyPasswordHash
	t.Cleanup(func() { dummyPasswordHash = originalDummy })
	dummyCalled := false
	dummyPasswordHash = func() string {
		dummyCalled = true
		return "unused fixture"
	}
	_, err = new(Service).verifyStoredPassword(t.Context(), uuid.Nil, "", true, "synthetic candidate")
	pub, ok = errs.As(err)
	if !ok || pub.Code != "auth_busy" || dummyCalled {
		t.Fatalf("saturated dummy verification used its hash: err=%v, initialized=%t", err, dummyCalled)
	}

	// Canceled context exits immediately without waiting.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := acquirePasswordHashSlot(ctx); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
