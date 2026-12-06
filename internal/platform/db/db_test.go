package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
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

var registerDBTelemetryStubOnce sync.Once

type dbTelemetryStubDriver struct{}
type dbTelemetryStubConn struct{}
type dbTelemetryStubTx struct{}

func (dbTelemetryStubDriver) Open(string) (driver.Conn, error) { return dbTelemetryStubConn{}, nil }
func (dbTelemetryStubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (dbTelemetryStubConn) Close() error              { return nil }
func (dbTelemetryStubConn) Begin() (driver.Tx, error) { return dbTelemetryStubTx{}, nil }
func (dbTelemetryStubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return dbTelemetryStubTx{}, nil
}
func (dbTelemetryStubTx) Commit() error   { return nil }
func (dbTelemetryStubTx) Rollback() error { return nil }

func openDBTelemetryStub(t *testing.T) *sql.DB {
	t.Helper()
	registerDBTelemetryStubOnce.Do(func() {
		sql.Register("ones_db_telemetry_stub", dbTelemetryStubDriver{})
	})
	conn, err := sql.Open("ones_db_telemetry_stub", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestTxManagerEmitsTracingDurationAndSlowOpMetrics(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevMP := otel.GetMeterProvider()
	prevThreshold := DefaultSlowTxThreshold()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		SetDefaultSlowTxThreshold(prevThreshold)
	})

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	otel.SetMeterProvider(mp)
	otel.SetTracerProvider(tp)

	conn := openDBTelemetryStub(t)
	mgr := NewTxManager(conn, WithSlowTxThreshold(1*time.Millisecond))

	parentCtx, parentSpan := tp.Tracer("test").Start(t.Context(), "parent.request")
	if err := mgr.ReadOnly(parentCtx, func(*sql.Tx) error {
		time.Sleep(5 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatalf("ReadOnly failed: %v", err)
	}
	wantErr := errors.New("boom")
	if err := mgr.ReadWrite(parentCtx, func(*sql.Tx) error {
		return wantErr
	}); !errors.Is(err, wantErr) {
		t.Fatalf("ReadWrite err = %v, want %v", err, wantErr)
	}
	parentSpan.End()

	spans := recorder.Ended()
	if len(spans) != 3 {
		t.Fatalf("expected 3 spans (2 db.tx + parent), got %d", len(spans))
	}
	if spans[0].Name() != "db.tx" || spans[0].Parent().SpanID() != parentSpan.SpanContext().SpanID() {
		t.Fatalf("first db.tx span did not inherit parent trace context: name=%q parent=%s", spans[0].Name(), spans[0].Parent().SpanID())
	}
	if spans[1].Name() != "db.tx" || spans[1].Status().Code != codes.Error {
		t.Fatalf("failed db.tx span missing error status: %+v", spans[1].Status())
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	var sawDuration, sawSlow bool
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "ones.db.tx.duration":
				sawDuration = true
			case "ones.db.slow_operations":
				sum := m.Data.(metricdata.Sum[int64])
				for _, dp := range sum.DataPoints {
					if dp.Value >= 1 {
						sawSlow = true
					}
				}
			}
		}
	}
	if !sawDuration || !sawSlow {
		t.Fatalf("missing expected DB metrics: duration=%t slow=%t", sawDuration, sawSlow)
	}
}
