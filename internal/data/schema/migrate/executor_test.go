package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func TestInstallerOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	observer := stdlib.OpenDB(*pgfixture.ConnectionConfig(t, db))
	defer observer.Close()
	exec := func(t *testing.T, query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	// Keep views bound to the real ledger. Each rejection needs only a
	// disposable copy of that table, not another installation.
	exec(t, "ALTER TABLE schema_migrations RENAME TO saved_ledger")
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
			exec(t, "CREATE TABLE schema_migrations (LIKE saved_ledger INCLUDING ALL); INSERT INTO schema_migrations SELECT * FROM saved_ledger")
			if name != "missing" {
				defer exec(t, "DROP TABLE schema_migrations")
			}
			exec(t, change)
			calls := 0
			err := schema.Migrate(ctx, db, func(context.Context, *sql.Tx) error { calls++; return nil })
			if !errors.Is(err, schema.RuntimeSchemaMismatch) || calls != 0 {
				t.Fatalf("invalid baseline: err=%v seed calls=%d", err, calls)
			}
		})
	}
	exec(t, "ALTER TABLE saved_ledger RENAME TO schema_migrations")

	// A session's own lock timeout must not cut short the statement budget.
	plan, err := migrate.Embedded(os.DirFS(".."))
	if err != nil {
		t.Fatal(err)
	}
	plan.Refresh = func(context.Context, *sql.Tx) error { return nil }
	plan.LockTimeout = 10 * time.Millisecond
	plan.StatementTimeout = 100 * time.Millisecond
	tx, err := observer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(49464612282)"); err != nil {
		t.Fatal(err)
	}
	err = plan.Apply(ctx, db)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "57014" {
		t.Fatalf("expected statement timeout, got %v", err)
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
	var free bool
	if err := observer.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(49464612282)").Scan(&free); err != nil || !free {
		t.Fatalf("independent lock probe after failure of backend %d: acquired=%t, err=%v", holder, free, err)
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	for _, outcome := range []string{"commit", "rollback"} {
		t.Run(outcome, func(t *testing.T) {
			name := pgfixture.Identifier("install_")
			exec(t, "CREATE SCHEMA "+name)
			defer exec(t, "DROP SCHEMA "+name+" CASCADE")
			cfg := pgfixture.ConnectionConfig(t, db)
			cfg.RuntimeParams["search_path"] = name
			cfg.RuntimeParams["lock_timeout"] = "10ms"
			installers := stdlib.OpenDB(*cfg)
			defer installers.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			// The table records which backend actually installed the baseline.
			const ddl = `CREATE TABLE installer AS SELECT pg_backend_pid() AS pid;
				CREATE TABLE runtime_grant_checksums(role_name text);
				CREATE VIEW runtime_service_grants AS SELECT NULL::text AS role_name WHERE false;`
			first, err := migrate.Embedded(fstest.MapFS{"migrations/" + migrate.Name: {Data: []byte(ddl)}})
			if err != nil {
				t.Fatal(err)
			}
			first.LockTimeout = 50 * time.Millisecond
			second := first
			var pid, installed, refreshed, calls int
			second.Refresh = func(ctx context.Context, tx *sql.Tx) error {
				calls++
				return tx.QueryRowContext(ctx, `SELECT pid, pg_backend_pid() FROM installer, schema_migrations
					WHERE name=$1 AND checksum=$2 AND current_setting('lock_timeout')='50ms'`,
					migrate.Name, second.Checksum()).Scan(&installed, &refreshed)
			}
			var fail error
			if outcome == "rollback" {
				fail = injected
			}
			done := make(chan error, 1)
			first.Refresh = func(ctx context.Context, tx *sql.Tx) error {
				if err := tx.QueryRowContext(ctx, "SELECT pid FROM installer").Scan(&pid); err != nil {
					return err
				}
				go func() { done <- second.Apply(ctx, installers) }()
				pgfixture.WaitForBlockedStatement(t, ctx, observer, pid, "pg_advisory_xact_lock(49464612282)", done)
				select {
				case err := <-done:
					t.Fatalf("second installer stopped before release: %v", err)
				case <-time.After(2 * first.LockTimeout):
				}
				return fail
			}
			if err := first.Apply(ctx, installers); pid == 0 || !errors.Is(err, fail) {
				t.Fatalf("first installer pid=%d: %v, want %v", pid, err, fail)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			want := pid
			if fail != nil {
				want = refreshed
			}
			if calls != 1 || refreshed == pid || installed != want {
				t.Fatalf("first=%d second=%d refreshes=%d installed by %d, want %d", pid, refreshed, calls, installed, want)
			}
		})
	}
}
