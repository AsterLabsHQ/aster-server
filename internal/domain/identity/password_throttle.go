package identity

import (
	"context"
	"crypto/sha256"
	"runtime"
	"sync"
	"time"

	"github.com/alexedwards/argon2id"

	"ones.local/backend/internal/platform/errs"
)

const (
	defaultPasswordHashWaitTimeout = 250 * time.Millisecond
	maxAbsentThrottleEntries       = 4096
	absentThrottleIdleTTL          = 30 * time.Minute
)

func defaultArgon2Concurrency() int {
	n := runtime.GOMAXPROCS(0)
	if n < 2 {
		return 2
	}
	if n > 8 {
		return 8
	}
	return n
}

var (
	passwordHashGateMu    sync.RWMutex
	passwordHashGate      = make(chan struct{}, defaultArgon2Concurrency())
	passwordHashWaitLimit = defaultPasswordHashWaitTimeout
)

func acquirePasswordHashSlot(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	passwordHashGateMu.RLock()
	gate := passwordHashGate
	waitLimit := passwordHashWaitLimit
	passwordHashGateMu.RUnlock()

	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	default:
	}

	timer := time.NewTimer(waitLimit)
	defer timer.Stop()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errs.TooManyRequests("auth_busy", "认证服务繁忙，请稍后再试")
	}
}

func hashPassword(ctx context.Context, password string) (string, error) {
	release, err := acquirePasswordHashSlot(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return argon2id.CreateHash(password, passwordHashParams)
}

func verifyPasswordHash(ctx context.Context, password, hash string) (bool, error) {
	release, err := acquirePasswordHashSlot(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	return argon2id.ComparePasswordAndHash(password, hash)
}

type loginAttemptState struct {
	failures    int
	lockedUntil time.Time
	lastSeen    time.Time
}

// loginAttemptThrottle tracks failure counts and backoff deadlines per normalized
// login digest so unconfigured or absent logins enforce the same lockout policy
// as persisted password records.
type loginAttemptThrottle struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]loginAttemptState
}

func newLoginAttemptThrottle() *loginAttemptThrottle {
	return &loginAttemptThrottle{entries: make(map[[sha256.Size]byte]loginAttemptState)}
}

func loginThrottleKey(login string) [sha256.Size]byte {
	return sha256.Sum256([]byte(login))
}

func lockoutDurationForFailures(previousFailures int) time.Duration {
	if previousFailures < 4 {
		return 0
	}
	shift := previousFailures - 4
	if shift > 4 {
		shift = 4
	}
	d := time.Minute << shift
	if d > 15*time.Minute {
		return 15 * time.Minute
	}
	return d
}

func (t *loginAttemptThrottle) isLocked(login string, now time.Time) bool {
	if t == nil {
		return false
	}
	key := loginThrottleKey(login)
	t.mu.Lock()
	defer t.mu.Unlock()
	state, ok := t.entries[key]
	if !ok {
		return false
	}
	if !state.lockedUntil.IsZero() && state.lockedUntil.After(now) {
		return true
	}
	if now.Sub(state.lastSeen) > absentThrottleIdleTTL {
		delete(t.entries, key)
	}
	return false
}

func (t *loginAttemptThrottle) recordFailure(login string, now time.Time) {
	if t == nil {
		return
	}
	key := loginThrottleKey(login)
	t.mu.Lock()
	defer t.mu.Unlock()
	state, ok := t.entries[key]
	if ok && now.Sub(state.lastSeen) > absentThrottleIdleTTL && !state.lockedUntil.After(now) {
		state = loginAttemptState{}
	}
	if !ok && len(t.entries) >= maxAbsentThrottleEntries {
		t.evictLocked(now)
	}
	duration := lockoutDurationForFailures(state.failures)
	state.failures++
	state.lastSeen = now
	if duration > 0 {
		state.lockedUntil = now.Add(duration)
	}
	t.entries[key] = state
}

func (t *loginAttemptThrottle) clear(login string) {
	if t == nil {
		return
	}
	key := loginThrottleKey(login)
	t.mu.Lock()
	delete(t.entries, key)
	t.mu.Unlock()
}

func (t *loginAttemptThrottle) evictLocked(now time.Time) {
	var oldestKey [sha256.Size]byte
	var oldestTime time.Time
	for k, v := range t.entries {
		if now.Sub(v.lastSeen) > absentThrottleIdleTTL && !v.lockedUntil.After(now) {
			delete(t.entries, k)
			continue
		}
		if oldestTime.IsZero() || v.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.lastSeen
		}
	}
	if len(t.entries) >= maxAbsentThrottleEntries && !oldestTime.IsZero() {
		delete(t.entries, oldestKey)
	}
}
