package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	// PostgreSQL stacks savepoints of the same name in LIFO order, allowing
	// arbitrary nesting depth with static SQL constants that pass archguard.
	sqlCreateSavepoint   = "SAVEPOINT ones_tx_savepoint"
	sqlRollbackSavepoint = "ROLLBACK TO SAVEPOINT ones_tx_savepoint"
	sqlReleaseSavepoint  = "RELEASE SAVEPOINT ones_tx_savepoint"
)

var (
	// ErrNilDB indicates a TxManager was constructed or invoked without a *sql.DB.
	ErrNilDB = errors.New("db: nil *sql.DB")
	// ErrNilTransaction indicates a savepoint operation was called with a nil *sql.Tx.
	ErrNilTransaction = errors.New("db: nil *sql.Tx")
	// ErrRollbackSavepoint may be returned by a WithSavepoint callback to
	// roll back the savepoint cleanly without returning an error to the caller.
	ErrRollbackSavepoint = errors.New("db: intentional savepoint rollback")
)

// RetryPolicy controls transient transaction retry behavior.
type RetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	ShouldRetry    func(error) bool
	Sleep          func(context.Context, time.Duration) error
}

// DefaultRetryPolicy returns the standard retry policy for PostgreSQL
// serialization failures (40001) and deadlocks (40P01).
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts:    3,
		InitialBackoff: 15 * time.Millisecond,
		MaxBackoff:     250 * time.Millisecond,
		ShouldRetry:    IsRetryableTxError,
	}
}

// TxManager coordinates PostgreSQL transactions, snapshots, and retries.
type TxManager struct {
	db *sql.DB
}

// NewTxManager constructs a TxManager bound to conn.
func NewTxManager(conn *sql.DB) *TxManager {
	return &TxManager{db: conn}
}

// DB exposes the underlying *sql.DB for health checks and composition roots.
func (m *TxManager) DB() *sql.DB {
	if m == nil {
		return nil
	}
	return m.db
}

// Ping verifies database connectivity.
func (m *TxManager) Ping(ctx context.Context) error {
	if m == nil || m.db == nil {
		return ErrNilDB
	}
	return m.db.PingContext(ctx)
}

// Stats returns current *sql.DB pool statistics.
func (m *TxManager) Stats() sql.DBStats {
	if m == nil || m.db == nil {
		return sql.DBStats{}
	}
	return m.db.Stats()
}

// ReadOnly executes fn inside a read-only REPEATABLE READ snapshot transaction.
func (m *TxManager) ReadOnly(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return m.WithTx(ctx, &sql.TxOptions{
		ReadOnly:  true,
		Isolation: sql.LevelRepeatableRead,
	}, fn)
}

// ReadWrite executes fn inside a read-write READ COMMITTED transaction.
func (m *TxManager) ReadWrite(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return m.WithTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelReadCommitted,
	}, fn)
}

// WithTx executes fn inside a transaction configured with opts, rolling back on
// any error or panic and committing when fn returns nil.
func (m *TxManager) WithTx(ctx context.Context, opts *sql.TxOptions, fn func(tx *sql.Tx) error) error {
	if m == nil || m.db == nil {
		return ErrNilDB
	}
	tx, err := m.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// WithRetry executes WithTx with bounded exponential backoff retries for errors
// accepted by policy.ShouldRetry (defaulting to IsRetryableTxError).
func (m *TxManager) WithRetry(ctx context.Context, opts *sql.TxOptions, policy RetryPolicy, fn func(tx *sql.Tx) error) error {
	if m == nil || m.db == nil {
		return ErrNilDB
	}
	normalized := normalizeRetryPolicy(policy)
	delay := normalized.InitialBackoff
	var lastErr error
	for attempt := 1; attempt <= normalized.MaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := m.WithTx(ctx, opts, fn)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == normalized.MaxAttempts || !normalized.ShouldRetry(err) {
			return err
		}
		if err := normalized.Sleep(ctx, delay); err != nil {
			return err
		}
		delay = nextBackoff(delay, normalized.MaxBackoff)
	}
	return lastErr
}

// WithSavepoint runs fn inside a PostgreSQL savepoint on tx.
//
// When fn returns nil, the savepoint is released. When fn returns
// ErrRollbackSavepoint, the savepoint is rolled back and released, and nil is
// returned. When fn returns any other error, the savepoint is rolled back and
// released and fn's error is returned so the outer transaction may continue.
func WithSavepoint(ctx context.Context, tx *sql.Tx, fn func() error) error {
	if tx == nil {
		return ErrNilTransaction
	}
	if _, err := tx.ExecContext(ctx, sqlCreateSavepoint); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_, _ = tx.ExecContext(ctx, sqlRollbackSavepoint)
			_, _ = tx.ExecContext(ctx, sqlReleaseSavepoint)
		}
	}()
	err := fn()
	if err == nil {
		if _, relErr := tx.ExecContext(ctx, sqlReleaseSavepoint); relErr != nil {
			return relErr
		}
		done = true
		return nil
	}
	_, rbErr := tx.ExecContext(ctx, sqlRollbackSavepoint)
	_, relErr := tx.ExecContext(ctx, sqlReleaseSavepoint)
	done = true
	if errors.Is(err, ErrRollbackSavepoint) {
		return errors.Join(rbErr, relErr)
	}
	return errors.Join(err, rbErr, relErr)
}

func normalizeRetryPolicy(policy RetryPolicy) RetryPolicy {
	defaults := DefaultRetryPolicy()
	if policy.MaxAttempts <= 0 {
		policy.MaxAttempts = defaults.MaxAttempts
	}
	if policy.InitialBackoff <= 0 {
		policy.InitialBackoff = defaults.InitialBackoff
	}
	if policy.MaxBackoff <= 0 {
		policy.MaxBackoff = defaults.MaxBackoff
	}
	if policy.MaxBackoff < policy.InitialBackoff {
		policy.MaxBackoff = policy.InitialBackoff
	}
	if policy.ShouldRetry == nil {
		policy.ShouldRetry = defaults.ShouldRetry
	}
	if policy.Sleep == nil {
		policy.Sleep = sleepWithContext
	}
	return policy
}

func nextBackoff(current, limit time.Duration) time.Duration {
	if current >= limit {
		return limit
	}
	doubled := current * 2
	if doubled > limit || doubled <= 0 {
		return limit
	}
	return doubled
}

func sleepWithContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
