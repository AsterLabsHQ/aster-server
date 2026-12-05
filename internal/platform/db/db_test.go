package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresErrorClassifiers(t *testing.T) {
	cases := []struct {
		code      string
		unique    bool
		fk        bool
		check     bool
		retryable bool
	}{
		{SQLStateUniqueViolation, true, false, false, false},
		{SQLStateForeignKeyViolation, false, true, false, false},
		{SQLStateCheckViolation, false, false, true, false},
		{SQLStateSerializationFailure, false, false, false, true},
		{SQLStateDeadlockDetected, false, false, false, true},
		{"42P01", false, false, false, false},
	}
	for _, tc := range cases {
		wrapped := fmt.Errorf("exec: %w", &pgconn.PgError{Code: tc.code})
		gotCode, ok := SQLState(wrapped)
		if !ok || gotCode != tc.code {
			t.Fatalf("SQLState(%s) = (%q, %t)", tc.code, gotCode, ok)
		}
		if IsUniqueViolation(wrapped) != tc.unique ||
			IsForeignKeyViolation(wrapped) != tc.fk ||
			IsCheckViolation(wrapped) != tc.check ||
			IsRetryableTxError(wrapped) != tc.retryable {
			t.Errorf("misclassified SQLSTATE %s", tc.code)
		}
	}
	if _, ok := SQLState(errors.New("plain")); ok {
		t.Fatal("SQLState unexpectedly matched non-pg error")
	}
	if !IsNoRows(fmt.Errorf("load: %w", sql.ErrNoRows)) {
		t.Fatal("IsNoRows did not match wrapped sql.ErrNoRows")
	}
}

func TestNilDBAndTxGuards(t *testing.T) {
	var nilMgr *TxManager
	if !errors.Is(nilMgr.Ping(t.Context()), ErrNilDB) {
		t.Fatal("nil TxManager Ping did not return ErrNilDB")
	}
	if !errors.Is(nilMgr.ReadOnly(t.Context(), func(*sql.Tx) error { return nil }), ErrNilDB) {
		t.Fatal("nil TxManager ReadOnly did not return ErrNilDB")
	}
	if !errors.Is(nilMgr.ReadWrite(t.Context(), func(*sql.Tx) error { return nil }), ErrNilDB) {
		t.Fatal("nil TxManager ReadWrite did not return ErrNilDB")
	}
	if !errors.Is(nilMgr.WithRetry(t.Context(), nil, DefaultRetryPolicy(), func(*sql.Tx) error { return nil }), ErrNilDB) {
		t.Fatal("nil TxManager WithRetry did not return ErrNilDB")
	}
	if !errors.Is(WithSavepoint(t.Context(), nil, func() error { return nil }), ErrNilTransaction) {
		t.Fatal("WithSavepoint(nil) did not return ErrNilTransaction")
	}
	if ApplyPoolConfig(nil, PoolConfig{}) == nil {
		t.Fatal("ApplyPoolConfig(nil) unexpectedly succeeded")
	}
}

func TestNormalizeRetryPolicyAndBackoff(t *testing.T) {
	policy := normalizeRetryPolicy(RetryPolicy{MaxAttempts: 0, InitialBackoff: 0, MaxBackoff: 0})
	if policy.MaxAttempts != 3 || policy.InitialBackoff != 15*time.Millisecond || policy.MaxBackoff != 250*time.Millisecond {
		t.Fatalf("unexpected default retry policy: %+v", policy)
	}
	if got := nextBackoff(15*time.Millisecond, 25*time.Millisecond); got != 25*time.Millisecond {
		t.Fatalf("nextBackoff = %v, want 25ms", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(sleepWithContext(ctx, time.Minute), context.Canceled) {
		t.Fatal("sleepWithContext did not honor canceled context")
	}
}
