package bench

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type capturedSQL struct {
	SQL      string
	Args     []any
	Duration time.Duration
}

type sqlCaptureTracer struct {
	mu      sync.Mutex
	enabled bool
	queries []capturedSQL
}

type traceStartKey struct{}

type traceStartInfo struct {
	sql     string
	args    []any
	started time.Time
}

func (t *sqlCaptureTracer) reset(enable bool) {
	t.mu.Lock()
	t.enabled = enable
	t.queries = t.queries[:0]
	t.mu.Unlock()
}

func (t *sqlCaptureTracer) snapshot() []capturedSQL {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.queries)
}

func (t *sqlCaptureTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.mu.Lock()
	active := t.enabled
	t.mu.Unlock()
	if !active {
		return ctx
	}
	argsCopy := make([]any, len(data.Args))
	copy(argsCopy, data.Args)
	return context.WithValue(ctx, traceStartKey{}, traceStartInfo{
		sql:     data.SQL,
		args:    argsCopy,
		started: time.Now(),
	})
}

func (t *sqlCaptureTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	info, ok := ctx.Value(traceStartKey{}).(traceStartInfo)
	if !ok || data.Err != nil {
		return
	}
	trimmed := strings.TrimSpace(info.sql)
	upper := strings.ToUpper(trimmed)
	if !strings.HasPrefix(upper, "SELECT") && !strings.HasPrefix(upper, "WITH") {
		return
	}
	t.mu.Lock()
	if t.enabled {
		t.queries = append(t.queries, capturedSQL{
			SQL:      trimmed,
			Args:     info.args,
			Duration: time.Since(info.started),
		})
	}
	t.mu.Unlock()
}

// openTracedDB opens a single-purpose sql.DB instrumented with sqlCaptureTracer so we can
// capture the exact SQL statements & bound args of slow scenarios and run EXPLAIN (ANALYZE, BUFFERS).
func openTracedDB(dsn string) (*sql.DB, *sqlCaptureTracer, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, err
	}
	tracer := &sqlCaptureTracer{}
	cfg.Tracer = tracer
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	return db, tracer, nil
}

// ExplainCapture holds an EXPLAIN (ANALYZE, BUFFERS) output for a slow query captured during a scenario.
type ExplainCapture struct {
	QueryDurationMs float64 `json:"queryDurationMs"`
	SQLPreview      string  `json:"sqlPreview"`
	Plan            string  `json:"plan"`
}

func captureHierarchyExplain(ctx context.Context, db *sql.DB, captured []capturedSQL) []ExplainCapture {
	for _, query := range captured {
		// The ordered row selection is the actual child-page body or batched
		// first-screen expansion. Avoid capturing a parent check or a count.
		if strings.Contains(query.SQL, "FROM record_links edge JOIN") && strings.Contains(query.SQL, "ORDER BY array_position(") {
			return captureSlowExplains(ctx, db, []capturedSQL{query}, 1)
		}
	}
	return nil
}

// captureSlowExplains runs EXPLAIN (ANALYZE, BUFFERS) on up to maxPlans slowest captured queries.
func captureSlowExplains(ctx context.Context, db *sql.DB, captured []capturedSQL, maxPlans int) []ExplainCapture {
	if len(captured) == 0 || maxPlans <= 0 {
		return nil
	}
	// Sort descending by observed duration and deduplicate by SQL text.
	sorted := slices.Clone(captured)
	slices.SortFunc(sorted, func(a, b capturedSQL) int {
		if a.Duration > b.Duration {
			return -1
		}
		if a.Duration < b.Duration {
			return 1
		}
		return 0
	})
	seen := make(map[string]bool)
	var out []ExplainCapture
	for _, q := range sorted {
		if len(out) >= maxPlans {
			break
		}
		if seen[q.SQL] {
			continue
		}
		seen[q.SQL] = true

		plan, err := runExplainAnalyze(ctx, db, q.SQL, q.Args)
		if err != nil {
			plan = fmt.Sprintf("(EXPLAIN ANALYZE failed: %v)", err)
		}
		preview := strings.Join(strings.Fields(q.SQL), " ")
		if len(preview) > 220 {
			preview = preview[:220] + "..."
		}
		out = append(out, ExplainCapture{
			QueryDurationMs: float64(q.Duration.Microseconds()) / 1000.0,
			SQLPreview:      preview,
			Plan:            plan,
		})
	}
	return out
}

func runExplainAnalyze(ctx context.Context, db *sql.DB, query string, args []any) (string, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var sb strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return "", err
		}
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n"), rows.Err()
}
