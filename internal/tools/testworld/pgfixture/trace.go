package pgfixture

import (
	"context"
	"database/sql"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type TracedStatement struct {
	SQL  string
	Args []any
}

// QueryTrace collects statements and their bind arguments during a test operation.
type QueryTrace struct {
	mu         sync.Mutex
	capturing  bool
	statements []TracedStatement
}

func (trace *QueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.capturing {
		trace.statements = append(trace.statements, TracedStatement{SQL: query.SQL, Args: slices.Clone(query.Args)})
	}
	return ctx
}

func (*QueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *QueryTrace) Capture(run func() error) ([]TracedStatement, error) {
	trace.mu.Lock()
	trace.capturing = true
	trace.mu.Unlock()
	err := run()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.capturing = false
	statements := trace.statements
	trace.statements = nil
	return statements, err
}

type backendPIDTraceKey struct{}

// WithBackendPIDTrace requests a nonblocking report of the connection used by a query.
func WithBackendPIDTrace(ctx context.Context, pids chan int32) context.Context {
	return context.WithValue(ctx, backendPIDTraceKey{}, pids)
}

// BackendPIDTracer records which connection is executing a query in a concurrency fixture.
type BackendPIDTracer struct{}

func (BackendPIDTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if pids, ok := ctx.Value(backendPIDTraceKey{}).(chan int32); ok {
		select {
		case pids <- int32(conn.PgConn().PID()):
		default:
		}
	}
	return ctx
}

func (BackendPIDTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// WaitForBlockedStatement confirms a specific statement waits for a backend.
func WaitForBlockedStatement(t *testing.T, ctx context.Context, db *sql.DB, blocker int, statement string, done <-chan error) int {
	t.Helper()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var pid int
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE((SELECT pid FROM pg_stat_activity
			WHERE $1::integer = ANY(pg_blocking_pids(pid)) AND strpos(query,$2) > 0 LIMIT 1),0)`, blocker, statement).Scan(&pid))
		if pid != 0 {
			return pid
		}
		select {
		case err := <-done:
			t.Fatalf("%s finished without waiting for backend %d: %v", statement, blocker, err)
		case <-ctx.Done():
			t.Fatalf("%s did not wait for backend %d: %v", statement, blocker, ctx.Err())
		case <-poll.C:
		}
	}
}
