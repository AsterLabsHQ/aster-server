package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestRejectHistoryOnPostgres(t *testing.T) {
	for name, change := range map[string]string{
		"rename":    "UPDATE schema_migrations SET name='0002_renamed.sql' WHERE version=2",
		"digest":    "UPDATE schema_migrations SET checksum='changed' WHERE version=2",
		"gap":       "DELETE FROM schema_migrations WHERE version=1",
		"truncated": "DELETE FROM schema_migrations WHERE version>1",
		"insert": `UPDATE schema_migrations SET version=version+1000 WHERE version>1; UPDATE schema_migrations SET version=version-999 WHERE version>1000;
			INSERT INTO schema_migrations(version,name,checksum) VALUES (2,'0002_insert.sql','new')`,
		"future": `INSERT INTO schema_migrations(version,name,checksum)
			SELECT max(version)+1,lpad((max(version)+1)::text,4,'0')||'_future.sql','new' FROM schema_migrations`,
		"floor":    "UPDATE schema_migrations SET min_compatible_version=1 WHERE version=2",
		"applying": "UPDATE schema_migrations SET state='applying' WHERE version=2",
	} {
		t.Run(name, func(t *testing.T) {
			db := pgfixture.Open(t, t.Context())
			execProbe(t, db, change)
			if err := schema.Migrate(t.Context(), db); !errors.Is(err, schema.RuntimeSchemaBehind) {
				t.Fatalf("expected history rejection, got %v", err)
			}
		})
	}
}

// Use template-filecopy or template-wal, or run packages serially (-p=1)
// in schema mode. Other schemas in the same database share advisory lock
// 49464612282 and can interfere with this test's 50 ms lock timeout.
func TestExecutorLockAndSessionOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := new(pgfixture.QueryTrace)
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	db.SetMaxOpenConns(1)
	observer := stdlib.OpenDB(*pgfixture.ConnectionConfig(t, db))
	defer observer.Close()
	plan, _ := indexPlan(t, indexDDL)
	plan.LockTimeout = 50 * time.Millisecond
	tx, err := observer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(49464612282)"); err != nil {
		t.Fatal(err)
	}
	statements, err := trace.Capture(func() error { return plan.Apply(ctx, db) })
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "55P03" {
		t.Fatalf("expected lock timeout 55P03, got %v", err)
	}
	attempts := 0
	for _, q := range statements {
		if q.SQL == "SELECT pg_advisory_lock(49464612282)" {
			attempts++
		}
	}
	if attempts != 3 {
		t.Fatalf("got %d lock attempts, want 3", attempts)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Fail inside Refresh, after verifying that this exact backend holds the
	// single-bigint session lock (pg_locks splits the key into two OIDs).
	var holder int
	injected := errors.New("injected refresh failure")
	err = schema.Migrate(ctx, db, func(ctx context.Context, tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT pid FROM pg_locks
			WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted
			  AND classid::bigint = (49464612282 >> 32)
			  AND objid::bigint = (49464612282 & 4294967295) AND objsubid = 1`).Scan(&holder); err != nil {
			return err
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatalf("expected failure while holding migration lock, got %v", err)
	}
	var replacement int
	if err := db.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&replacement); err != nil || replacement == holder {
		t.Fatalf("discarded PID %d, next PID %d, error %v", holder, replacement, err)
	}
	// Backend shutdown can finish after the client socket closes. Poll fresh
	// snapshots on the independent pool. The probe lock ends with each query.
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		var gone, acquired bool
		err := observer.QueryRowContext(wait, `SELECT NOT EXISTS (SELECT FROM pg_stat_activity WHERE pid = $1),
			pg_try_advisory_xact_lock(49464612282)`, holder).Scan(&gone, &acquired)
		if err != nil {
			t.Fatalf("checking exit of PID %d and release of migration lock: %v", holder, err)
		}
		if gone && acquired {
			break
		}
		select {
		case <-wait.Done():
			t.Fatalf("PID %d gone=%t lock acquired=%t", holder, gone, acquired)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM pg_locks WHERE locktype='advisory' AND pid=pg_backend_pid())`).Scan(&free); err != nil || !free {
		t.Fatalf("session retained migration lock: %v", err)
	}
}
