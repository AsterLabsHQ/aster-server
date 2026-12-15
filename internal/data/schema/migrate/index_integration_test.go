package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

// Disconnect at an exact statement boundary on the executor's own connection.
// Everything visible afterwards must have survived the loss of the session.
type indexCrash struct{ before string }

func (c *indexCrash) TraceQueryStart(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if c.before != "" && strings.HasPrefix(strings.TrimSpace(q.SQL), c.before) {
		c.before = ""
		_ = conn.Close(ctx)
	}
	return ctx
}

func (*indexCrash) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const (
	indexDDL    = "CREATE UNIQUE INDEX CONCURRENTLY recovery_idx ON recovery_probe (id)"
	dropDDL     = "-- aster:index-definition=CREATE UNIQUE INDEX recovery_idx ON recovery_probe USING btree (id)\nDROP INDEX CONCURRENTLY recovery_idx"
	markApplied = "UPDATE schema_migrations"
)

func migrationFiles(t *testing.T) fstest.MapFS {
	t.Helper()
	files := fstest.MapFS{}
	entries, err := os.ReadDir("../migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		data, err := os.ReadFile("../migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = &fstest.MapFile{Data: data}
	}
	return files
}

func indexPlan(t *testing.T, ddl string) (migrate.Plan, int64) {
	t.Helper()
	files := migrationFiles(t)
	version := int64(len(files) + 1)
	header := fmt.Sprintf("-- aster:phase=contract\n-- aster:no-transaction=true\n-- aster:min-compatible-version=%d\n", version)
	files[fmt.Sprintf("%04d_recovery.sql", version)] = &fstest.MapFile{Data: []byte(header + ddl + ";\n")}
	plan, err := migrate.Load(files)
	if err != nil {
		t.Fatal(err)
	}
	return plan, version
}

func execProbe(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func checkContract(t *testing.T, db *sql.DB, version int64, want string) string {
	t.Helper()
	var state, stamp string
	var minimum, floor int64
	err := db.QueryRowContext(t.Context(), `SELECT state, xmin::text, min_compatible_version,
		(SELECT min_compatible_version FROM runtime_schema_status)
		FROM schema_migrations WHERE version = $1`, version).Scan(&state, &stamp, &minimum, &floor)
	if err != nil || state != want || minimum != version || floor != version {
		t.Fatalf("contract state=%q minimum=%d floor=%d err=%v, want %q at %d", state, minimum, floor, err, want, version)
	}
	if err := schema.CheckRuntimeSchema(t.Context(), db); !errors.Is(err, schema.RuntimeSchemaUpgradeRequired) {
		t.Fatalf("old binary startup during %s: %v", state, err)
	}
	return stamp
}

func checkIndex(t *testing.T, db *sql.DB, present, ready bool) {
	t.Helper()
	var exists, valid bool
	err := db.QueryRowContext(t.Context(), `SELECT c.oid IS NOT NULL, coalesce(i.indisvalid AND i.indisready, false)
		FROM pg_namespace n
		LEFT JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = 'recovery_idx'
		LEFT JOIN pg_index i ON i.indexrelid = c.oid WHERE n.nspname = current_schema`).Scan(&exists, &valid)
	if err != nil || exists != present || valid != ready {
		t.Fatalf("index present=%t ready=%t err=%v, want %t/%t", exists, valid, err, present, ready)
	}
}

func indexOID(t *testing.T, db *sql.DB) uint32 {
	t.Helper()
	var oid uint32
	if err := db.QueryRowContext(t.Context(), "SELECT 'recovery_idx'::regclass::oid::bigint").Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func recoverCreateRemnant(t *testing.T, db *sql.DB, plan migrate.Plan, version int64) {
	t.Helper()
	ctx := t.Context()
	oid := indexOID(t, db)
	for _, confirmed := range []uint32{0, oid + 1} {
		if err := plan.RecoverWithOID(ctx, db, version, confirmed); !errors.Is(err, migrate.ErrPending) {
			t.Fatalf("expected refusal for confirmed OID %d, actual %d: %v", confirmed, oid, err)
		}
		if indexOID(t, db) != oid {
			t.Fatal("unconfirmed CREATE remnant was replaced")
		}
		checkContract(t, db, version, "applying")
	}
	if err := plan.RecoverWithOID(ctx, db, version, oid); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentIndexCrashRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, ddl, before string
		drop, present     bool
	}{
		{"before create", indexDDL, "CREATE UNIQUE INDEX CONCURRENTLY", false, false},
		{"after create", indexDDL, markApplied, false, true},
		{"before drop", dropDDL, "DROP INDEX CONCURRENTLY", true, true},
		{"after drop", dropDDL, markApplied, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			crash := new(indexCrash)
			db := pgfixture.OpenWithTracer(t, ctx, crash)
			plan, version := indexPlan(t, tc.ddl)
			execProbe(t, db, `CREATE TABLE recovery_probe (id integer);
				CREATE FUNCTION forbid_ledger_delete() RETURNS trigger LANGUAGE plpgsql AS
				$$ BEGIN RAISE EXCEPTION 'recovery deleted the original contract'; END $$;
				CREATE TRIGGER keep_contract BEFORE DELETE ON schema_migrations
					FOR EACH ROW EXECUTE FUNCTION forbid_ledger_delete()`)
			if tc.drop {
				execProbe(t, db, indexDDL)
			}
			crash.before = tc.before
			if err := plan.Apply(ctx, db); err == nil || crash.before != "" {
				t.Fatalf("did not disconnect before %s: %v", tc.before, err)
			}
			stamp := checkContract(t, db, version, "applying")
			if err := plan.Apply(ctx, db); err == nil {
				t.Fatal("ordinary apply retried an unfinished operation")
			}
			checkIndex(t, db, tc.present, tc.present)
			if tc.before != markApplied {
				// Recover the missing DDL, then lose the second session
				// before the in-place ledger update can commit.
				crash.before = markApplied
				if err := plan.Recover(ctx, db, version); err == nil || crash.before != "" {
					t.Fatalf("did not disconnect during recovery: %v", err)
				}
				checkIndex(t, db, !tc.drop, !tc.drop)
				if checkContract(t, db, version, "applying") != stamp {
					t.Fatal("recovery replaced the applying row")
				}
			}
			if !tc.drop {
				recoverCreateRemnant(t, db, plan, version)
			} else if err := plan.Recover(ctx, db, version); err != nil {
				t.Fatal(err)
			}
			checkIndex(t, db, !tc.drop, !tc.drop)
			checkContract(t, db, version, "applied")
			if err := plan.Apply(ctx, db); err != nil {
				t.Fatalf("rerun after recovery: %v", err)
			}
		})
	}
}

func TestConcurrentIndexInvalidAndCollision(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	plan, version := indexPlan(t, indexDDL)
	execProbe(t, db, `CREATE TABLE recovery_probe (id integer, other integer);
		INSERT INTO recovery_probe VALUES (1, 1), (1, 2)`)
	if err := plan.Apply(ctx, db); err == nil {
		t.Fatal("created a unique index over duplicate keys")
	}
	checkIndex(t, db, true, false)
	stamp := checkContract(t, db, version, "applying")
	execProbe(t, db, `DROP INDEX recovery_idx; CREATE UNIQUE INDEX recovery_idx ON recovery_probe (other)`)
	if err := plan.RecoverWithOID(ctx, db, version, indexOID(t, db)); err == nil {
		t.Fatal("recovery accepted a different index")
	}
	checkIndex(t, db, true, true)
	if checkContract(t, db, version, "applying") != stamp {
		t.Fatal("collision changed the applying row")
	}
	// The operator removes the unrelated index. A second failed build
	// leaves a real INVALID index for the next recovery to clean up.
	execProbe(t, db, "DROP INDEX recovery_idx")
	if err := plan.Recover(ctx, db, version); err == nil {
		t.Fatal("recovery ignored duplicate keys")
	}
	checkIndex(t, db, true, false)
	execProbe(t, db, "DELETE FROM recovery_probe WHERE other = 2")
	recoverCreateRemnant(t, db, plan, version)
	checkIndex(t, db, true, true)
	checkContract(t, db, version, "applied")
}

func TestConcurrentDropRejectsMismatchedTarget(t *testing.T) {
	ctx := t.Context()
	crash := new(indexCrash)
	db := pgfixture.OpenWithTracer(t, ctx, crash)
	plan, version := indexPlan(t, dropDDL)
	execProbe(t, db, "CREATE TABLE recovery_probe (id integer)")
	if err := plan.Apply(ctx, db); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected missing DROP target to fail preflight: %v", err)
	}
	execProbe(t, db, "CREATE INDEX recovery_idx ON recovery_probe (id)")
	if err := plan.Apply(ctx, db); err == nil {
		t.Fatal("dropped a different index")
	}
	checkIndex(t, db, true, true)
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations WHERE version = $1", version).Scan(&count); err != nil || count != 0 {
		t.Fatalf("preflight left %d ledger rows: %v", count, err)
	}
	execProbe(t, db, "DROP INDEX recovery_idx")
	execProbe(t, db, indexDDL)
	original := indexOID(t, db)
	crash.before = "DROP INDEX CONCURRENTLY"
	if err := plan.Apply(ctx, db); err == nil || crash.before != "" {
		t.Fatalf("did not disconnect before DROP: %v", err)
	}
	stamp := checkContract(t, db, version, "applying")
	var recorded uint32
	if err := db.QueryRowContext(ctx, "SELECT target_oid::bigint FROM schema_migrations WHERE version = $1", version).Scan(&recorded); err != nil || recorded != original {
		t.Fatalf("recorded DROP OID %d, want %d: %v", recorded, original, err)
	}
	execProbe(t, db, "ALTER INDEX recovery_idx RENAME TO renamed_idx")
	if err := plan.Recover(ctx, db, version); !errors.Is(err, migrate.ErrPending) || !strings.Contains(err.Error(), "still exists") {
		t.Fatalf("expected refusal for renamed DROP target %d: %v", original, err)
	}
	execProbe(t, db, "ALTER INDEX renamed_idx RENAME TO recovery_idx")
	if indexOID(t, db) != original || checkContract(t, db, version, "applying") != stamp {
		t.Fatal("recovery changed the renamed index or its pending contract")
	}
	execProbe(t, db, `DROP INDEX recovery_idx; CREATE INDEX recovery_idx ON recovery_probe (id)`)
	if err := plan.Recover(ctx, db, version); err == nil {
		t.Fatal("recovery dropped the wrong index")
	}
	checkIndex(t, db, true, true)
	checkContract(t, db, version, "applying")

	// Neither a valid replacement nor an INVALID one belongs to this DROP,
	// even when its definition is identical to the original's.
	rejectReplacement := func(ready bool) {
		t.Helper()
		replacement := indexOID(t, db)
		if replacement == original {
			t.Fatal("replacement must have a new OID")
		}
		if err := plan.Recover(ctx, db, version); !errors.Is(err, migrate.ErrPending) {
			t.Fatalf("expected refusal for replacement OID %d: %v", replacement, err)
		}
		checkIndex(t, db, true, ready)
		if indexOID(t, db) != replacement || checkContract(t, db, version, "applying") != stamp {
			t.Fatal("recovery changed the replacement index or its pending contract")
		}
	}
	execProbe(t, db, "DROP INDEX recovery_idx")
	execProbe(t, db, indexDDL)
	rejectReplacement(true)

	execProbe(t, db, `DROP INDEX recovery_idx; INSERT INTO recovery_probe VALUES (1), (1)`)
	if _, err := db.ExecContext(ctx, indexDDL); err == nil {
		t.Fatal("expected a failed concurrent build")
	}
	rejectReplacement(false)
}
