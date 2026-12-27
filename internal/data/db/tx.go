package db

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	// PostgreSQL stacks savepoints of the same name in LIFO order, allowing
	// arbitrary nesting depth with static SQL constants that pass archguard.
	sqlCreateSavepoint   = "SAVEPOINT ones_tx_savepoint"
	sqlRollbackSavepoint = "ROLLBACK TO SAVEPOINT ones_tx_savepoint"
	sqlReleaseSavepoint  = "RELEASE SAVEPOINT ones_tx_savepoint"

	dbInstrumentationScope = "github.com/AsterLabsHQ/aster-server/internal/data/db"
	initialSlowTxThreshold = 200 * time.Millisecond
)

var (
	txDurationBuckets = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

	defaultSlowTxThresholdNanos atomic.Int64
	cachedTxMetrics             atomic.Pointer[txMetricSet]
)

func init() {
	defaultSlowTxThresholdNanos.Store(int64(initialSlowTxThreshold))
}

// SetDefaultSlowTxThreshold sets the process-wide default threshold for
// flagging slow database transactions. A value <= 0 disables slow-tx marking.
func SetDefaultSlowTxThreshold(threshold time.Duration) {
	if threshold < 0 {
		threshold = 0
	}
	defaultSlowTxThresholdNanos.Store(int64(threshold))
}

// DefaultSlowTxThreshold returns the active default slow-transaction threshold.
func DefaultSlowTxThreshold() time.Duration {
	return time.Duration(defaultSlowTxThresholdNanos.Load())
}

type txMetricSet struct {
	mp       metric.MeterProvider
	duration metric.Float64Histogram
	slowOps  metric.Int64Counter
}

func currentTxMetrics() *txMetricSet {
	mp := otel.GetMeterProvider()
	if cached := cachedTxMetrics.Load(); cached != nil && cached.mp == mp {
		return cached
	}
	meter := mp.Meter(dbInstrumentationScope)
	duration, _ := meter.Float64Histogram(
		"ones.db.tx.duration",
		metric.WithDescription("Database transaction duration in seconds partitioned by mode and outcome."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(txDurationBuckets...),
	)
	slowOps, _ := meter.Int64Counter(
		"ones.db.slow_operations",
		metric.WithDescription("Count of slow database operations exceeding the configured threshold."),
		metric.WithUnit("{operation}"),
	)
	next := &txMetricSet{mp: mp, duration: duration, slowOps: slowOps}
	cachedTxMetrics.Store(next)
	return next
}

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

// TxManagerOption configures optional TxManager behavior.
type TxManagerOption func(*TxManager)

// WithSlowTxThreshold overrides the process-wide slow-transaction threshold for
// this TxManager. Zero disables slow-transaction counting on this manager.
func WithSlowTxThreshold(threshold time.Duration) TxManagerOption {
	return func(m *TxManager) {
		if threshold < 0 {
			threshold = 0
		}
		m.slowThreshold = threshold
		m.hasSlowThreshold = true
	}
}

// TxManager coordinates PostgreSQL transactions, snapshots, and retries.
type TxManager struct {
	db               *sql.DB
	slowThreshold    time.Duration
	hasSlowThreshold bool
}

// NewTxManager constructs a TxManager bound to conn.
func NewTxManager(conn *sql.DB, opts ...TxManagerOption) *TxManager {
	mgr := &TxManager{db: conn}
	for _, opt := range opts {
		if opt != nil {
			opt(mgr)
		}
	}
	return mgr
}

func (m *TxManager) effectiveSlowThreshold() time.Duration {
	if m != nil && m.hasSlowThreshold {
		return m.slowThreshold
	}
	return DefaultSlowTxThreshold()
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
func (m *TxManager) WithTx(ctx context.Context, opts *sql.TxOptions, fn func(tx *sql.Tx) error) (txErr error) {
	if m == nil || m.db == nil {
		return ErrNilDB
	}
	mode := "read_write"
	if opts != nil && opts.ReadOnly {
		mode = "read_only"
	}
	start := time.Now()
	tracer := otel.GetTracerProvider().Tracer(dbInstrumentationScope)
	spanCtx, span := tracer.Start(ctx, "db.tx",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("db.system.name", "postgresql"),
			attribute.String("db.operation.name", "tx"),
			attribute.String("ones.db.tx.mode", mode),
		),
	)
	panicked := true
	defer func() {
		elapsed := time.Since(start)
		outcome := "ok"
		if panicked || txErr != nil {
			outcome = "error"
			if txErr != nil {
				span.RecordError(txErr)
				span.SetStatus(codes.Error, "tx_failed")
			} else {
				span.SetStatus(codes.Error, "tx_panic")
			}
		}
		metrics := currentTxMetrics()
		if metrics.duration != nil {
			metrics.duration.Record(spanCtx, elapsed.Seconds(), metric.WithAttributes(
				attribute.String("mode", mode),
				attribute.String("outcome", outcome),
			))
		}
		if threshold := m.effectiveSlowThreshold(); threshold > 0 && elapsed >= threshold {
			span.SetAttributes(attribute.Bool("ones.db.slow", true))
			if metrics.slowOps != nil {
				metrics.slowOps.Add(spanCtx, 1, metric.WithAttributes(
					attribute.String("operation", "tx"),
					attribute.String("mode", mode),
				))
			}
		}
		span.End()
	}()

	tx, err := BeginManaged(spanCtx, m.db, opts)
	if err != nil {
		panicked = false
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()
	if err := fn(tx.Tx); err != nil {
		panicked = false
		return err
	}
	err = tx.Commit()
	panicked = false
	return err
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
		trace.SpanFromContext(ctx).AddEvent("db.tx.retry", trace.WithAttributes(attribute.Int("attempt", attempt)))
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
	restore := checkpointBatches(tx)
	rollback := func() error {
		_, err := tx.ExecContext(ctx, sqlRollbackSavepoint)
		restore()
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = rollback()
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
	rbErr := rollback()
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
