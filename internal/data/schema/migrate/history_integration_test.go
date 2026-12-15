package migrate_test

import (
	"errors"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestRejectHistoryOnPostgres(t *testing.T) {
	for name, change := range map[string]string{
		"rename":    "UPDATE schema_migrations SET name='0002_renamed.sql' WHERE version=2",
		"digest":    "UPDATE schema_migrations SET checksum='changed' WHERE version=2",
		"gap":       "DELETE FROM schema_migrations WHERE version=1",
		"truncated": "DELETE FROM schema_migrations WHERE version=2",
		"insert":    "UPDATE schema_migrations SET version=3 WHERE version=2; INSERT INTO schema_migrations(version,name,checksum) VALUES (2,'0002_insert.sql','new')",
		"future":    "INSERT INTO schema_migrations(version,name,checksum) VALUES (3,'0003_future.sql','new')",
		"floor":     "UPDATE schema_migrations SET min_compatible_version=1 WHERE version=2",
		"applying":  "UPDATE schema_migrations SET state='applying' WHERE version=2",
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

func TestExecutorLockAndSessionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	plan, _ := indexPlan(t, indexDDL)
	plan.LockTimeout = 50 * time.Millisecond
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(49464612282)"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err = plan.Apply(ctx, db); err == nil || time.Since(start) < 300*time.Millisecond {
		t.Fatalf("expected bounded lock retries, got %v after %v", err, time.Since(start))
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM pg_locks WHERE locktype='advisory' AND pid=pg_backend_pid())`).Scan(&free); err != nil || !free {
		t.Fatalf("session retained migration lock: %v", err)
	}
}
