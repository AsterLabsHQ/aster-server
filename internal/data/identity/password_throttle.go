package identity

import (
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/alexedwards/argon2id"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const defaultPasswordHashWaitTimeout = 250 * time.Millisecond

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
	// Resolve the dummy inside the gate for either path so initialization
	// does not add work only to the first unknown or locked account.
	dummy := dummyPasswordHash()
	if hash == "" {
		_, err := argon2id.ComparePasswordAndHash(password, dummy)
		return false, err
	}
	return argon2id.ComparePasswordAndHash(password, hash)
}
