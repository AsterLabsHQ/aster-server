package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func TestRejectInvalidBaselineOnPostgres(t *testing.T) {
	for name, change := range map[string]string{
		"rename":  "UPDATE schema_migrations SET name='other.sql'",
		"digest":  "UPDATE schema_migrations SET checksum='changed'",
		"empty":   "DELETE FROM schema_migrations",
		"extra":   "INSERT INTO schema_migrations (name,checksum) VALUES ('extra.sql','extra')",
		"missing": "DROP TABLE schema_migrations CASCADE",
		"shape":   "ALTER TABLE schema_migrations ADD COLUMN extra text",
		"default": "ALTER TABLE schema_migrations ALTER COLUMN applied_at SET DEFAULT clock_timestamp()",
	} {
		t.Run(name, func(t *testing.T) {
			db := pgfixture.Open(t, t.Context())
			if _, err := db.ExecContext(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			if err := schema.Migrate(t.Context(), db); !errors.Is(err, schema.RuntimeSchemaMismatch) {
				t.Fatalf("invalid baseline accepted: %v", err)
			}
		})
	}
}

// Use template-filecopy or template-wal, or run packages serially (-p=1)
// in schema mode. Other schemas in the same database share advisory lock
// 49464612282 and can interfere with this test's 50 ms lock timeout.
func TestTransactionLockOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := new(pgfixture.QueryTrace)
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	db.SetMaxOpenConns(1)
	observer := stdlib.OpenDB(*pgfixture.ConnectionConfig(t, db))
	defer observer.Close()
	plan, err := migrate.Embedded(os.DirFS(".."))
	if err != nil {
		t.Fatal(err)
	}
	plan.Refresh = func(context.Context, *sql.Tx) error { return nil }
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
		if q.SQL == "SELECT pg_catalog.pg_advisory_xact_lock(49464612282)" {
			attempts++
		}
	}
	if attempts != 1 {
		t.Fatalf("got %d lock attempts, want 1", attempts)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Fail inside Refresh, after verifying that this exact backend holds the
	// single-bigint transaction lock (pg_locks splits the key into two OIDs).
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
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM pg_locks WHERE locktype='advisory' AND pid=pg_backend_pid())`).Scan(&free); err != nil || !free {
		t.Fatalf("session retained migration lock: %v", err)
	}
}
