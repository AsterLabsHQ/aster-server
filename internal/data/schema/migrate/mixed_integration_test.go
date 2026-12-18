package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func incrementalPlan(t *testing.T, scripts ...string) (migrate.Plan, int) {
	t.Helper()
	files := migrationFiles(t)
	for _, script := range scripts {
		name := fmt.Sprintf("%04d_increment.sql", len(files)+1)
		files[name] = &fstest.MapFile{Data: []byte(script)}
	}
	plan, err := migrate.Load(files)
	if err != nil {
		t.Fatal(err)
	}
	return plan, len(files)
}

func TestMixedChainPublishesOnceOnPostgres(t *testing.T) {
	for _, tc := range []struct {
		name      string
		indexLast bool
		collision bool
	}{
		{"transaction index transaction", false, false},
		{"index last", true, false},
		{"resume after preflight failure", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := pgfixture.Open(t, ctx)
			scripts := []string{
				"CREATE TABLE mixed_probe (id bigint)",
				"-- aster:no-transaction=true\nCREATE INDEX CONCURRENTLY mixed_idx ON mixed_probe(id)",
			}
			if !tc.indexLast {
				scripts = append(scripts, "ALTER TABLE mixed_probe ADD COLUMN note text")
			}
			plan, head := incrementalPlan(t, scripts...)
			var refreshes, seeds int
			// Store the applied head in the seed to detect early publication
			// even if Refresh runs only once before a trailing index.
			var seed schema.SeedHook = func(ctx context.Context, tx *sql.Tx) error {
				seeds++
				_, err := tx.ExecContext(ctx, `INSERT INTO mixed_probe(id)
					SELECT max(version) FROM schema_migrations WHERE state = 'applied'`)
				return err
			}
			plan.Refresh = func(ctx context.Context, tx *sql.Tx) error {
				refreshes++
				if _, err := tx.ExecContext(ctx, `CREATE OR REPLACE VIEW runtime_service_grants_desired AS
					SELECT * FROM runtime_active_grants
					UNION ALL SELECT 'aster_runtime', 'mixed_probe', '', 's', '', 'probe', NULL, 2, 0`); err != nil {
					return err
				}
				return seed(ctx, tx)
			}
			checkPublication := func(want int) {
				t.Helper()
				var grants, rows, seededHead int
				err := db.QueryRowContext(ctx, `SELECT count(*), (SELECT count(*) FROM mixed_probe),
					(SELECT coalesce(max(id), 0) FROM mixed_probe)
					FROM runtime_service_grants_desired WHERE object_name = 'mixed_probe'`).Scan(&grants, &rows, &seededHead)
				if err != nil || grants != want || rows != want || refreshes != want || seeds != want || seededHead != want*head {
					t.Fatalf("refreshes=%d seeds=%d grants=%d rows=%d seeded head=%d, want %d publications at head %d: %v",
						refreshes, seeds, grants, rows, seededHead, want, head, err)
				}
			}
			if tc.collision {
				execProbe(t, db, "CREATE TABLE mixed_idx (id int)")
				if err := plan.Apply(ctx, db); err == nil {
					t.Fatal("index preflight ignored a name collision")
				}
				checkPublication(0)
				execProbe(t, db, "DROP TABLE mixed_idx")
			}
			if err := plan.Apply(ctx, db); err != nil {
				t.Fatal(err)
			}
			checkPublication(1)
		})
	}
}

func TestIncrementalTransactionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	plan, head := incrementalPlan(t,
		"CREATE TABLE first_increment (id int)",
		"CREATE TABLE failed_increment (id int); SELECT 1/0")
	var pg *pgconn.PgError
	if err := plan.Apply(ctx, db); !errors.As(err, &pg) || pg.Code != "22012" {
		t.Fatalf("expected division by zero in second increment, got %v", err)
	}
	var committed bool
	err := db.QueryRowContext(ctx, `SELECT to_regclass('first_increment') IS NOT NULL
		AND to_regclass('failed_increment') IS NULL
		AND max(version) = $1 AND bool_and(state = 'applied') FROM schema_migrations`, head-1).Scan(&committed)
	if err != nil || !committed {
		t.Fatalf("expected only the first increment and its ledger row to commit: %v", err)
	}
}
