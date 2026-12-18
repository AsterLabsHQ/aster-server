package server_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

// Install only a fixture for the next writer's projections. Keep the real
// runtime_object_privileges and runtime_schema_status checks in the read path.
func checkVersionedRuntime(t *testing.T, db, shared, identity, insights *sql.DB, openRole func(*testing.T, string) *sql.DB) {
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		must(t, err)
	}
	check := func(want error) {
		t.Helper()
		if err := schema.CheckServiceRuntimeSchema(ctx, identity, "identity"); !errors.Is(err, want) {
			t.Fatalf("identity startup: %v, want %v", err, want)
		}
	}
	// B2 must retain its three-column signature so an older migrator can
	// still replace the view after a code-only rollback.
	var columns string
	must(t, db.QueryRowContext(ctx, `SELECT string_agg(attname || ' ' || format_type(atttypid, atttypmod), ', ' ORDER BY attnum)
		FROM pg_attribute
		WHERE attrelid = 'runtime_schema_status'::regclass AND attnum > 0 AND NOT attisdropped`).Scan(&columns))
	const signature = "baseline_checksum text, privileges_ready boolean, role_grants_checksum text"
	if columns != signature {
		t.Fatalf("B2 status signature %q, want %q", columns, signature)
	}
	check(nil)
	exec(`ALTER TABLE schema_migrations ADD COLUMN version bigint NOT NULL DEFAULT 1,
			ADD COLUMN min_compatible_version bigint NOT NULL DEFAULT 0,
			ADD COLUMN state text NOT NULL DEFAULT 'applied';
		INSERT INTO schema_migrations(version, name, checksum, state) VALUES
			(2, '0002_expand.sql', 'future', 'applied'), (3, '0003_index.sql', 'future', 'applying');
		CREATE TABLE runtime_active_grants AS
			SELECT role_name, object_name, owner_service, permissions, task,
				grants_checksum AS role_grants_checksum, lock_column,
				1::bigint AS grants_version, 1::bigint AS min_compatible_grants_version
			FROM runtime_service_grants g;
		-- Preserve the implicit shared policy on existing B2 objects only.
		INSERT INTO runtime_active_grants
			SELECT role_name, object_name, '', CASE
				WHEN can_execute THEN 'x'
				WHEN can_use THEN 'USAGE'
				ELSE concat(CASE WHEN can_select THEN 's' END, CASE WHEN can_insert THEN 'i' END,
					CASE WHEN can_update OR update_column IS NOT NULL THEN 'u' END, CASE WHEN can_delete THEN 'd' END)
				END, '', (SELECT checksum FROM schema_migrations WHERE version = 1), NULL, 1, 1
			FROM runtime_object_privileges
			WHERE role_name = 'aster_runtime' AND object_name NOT IN ('schema_migrations', 'runtime_active_grants');
		CREATE VIEW runtime_service_grants_desired AS
			SELECT role_name, object_name, 2::bigint AS grants_version, 'pending'::text AS role_grants_checksum
			FROM runtime_service_grants`)
	statusSQL, err := os.ReadFile("../data/schema/runtime_status.sql")
	must(t, err)
	exec(string(statusSQL))
	checkVersions := func(wantActive sql.NullInt64) {
		t.Helper()
		var desired int64
		var active sql.NullInt64
		must(t, identity.QueryRowContext(ctx, `SELECT desired_grants_version, grants_version
			FROM runtime_schema_status`).Scan(&desired, &active))
		if desired != 2 || active != wantActive {
			t.Fatalf("identity grants: desired=%d active=%v, want 2 and %v", desired, active, wantActive)
		}
	}
	checkVersions(sql.NullInt64{Int64: 1, Valid: true})
	check(nil)
	checkIncompleteGrants(t, db, identity)
	must(t, schema.CheckRuntimeSchema(ctx, shared))
	if err := schema.CheckServiceRuntimeSchema(ctx, shared, "relay_v2"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("relay accepted shared credentials: %v", err)
	}
	assertRuntimeMutationDenied(t, shared, "SELECT * FROM runtime_active_grants")
	// B1b grants insights only UPDATE(runtime_lock) on records.
	must(t, schema.CheckServiceRuntimeSchema(ctx, insights, "insights"))
	exec("GRANT UPDATE ON records TO aster_insights_runtime")
	if err := schema.CheckServiceRuntimeSchema(ctx, insights, "insights"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("unexpected whole-table UPDATE on records: %v", err)
	}
	exec(`REVOKE UPDATE ON records FROM aster_insights_runtime;
		GRANT UPDATE(runtime_lock) ON records TO aster_insights_runtime`)
	must(t, schema.CheckServiceRuntimeSchema(ctx, insights, "insights"))
	for _, table := range []string{"schema_migrations", "runtime_active_grants"} {
		assertRuntimeMutationDenied(t, identity, "SELECT * FROM "+table)
	}
	exec("UPDATE schema_migrations SET min_compatible_version = 2 WHERE version = 3")
	check(schema.RuntimeSchemaUpgradeRequired)
	exec("UPDATE schema_migrations SET state = 'applied' WHERE version = 3")
	check(schema.RuntimeSchemaUpgradeRequired)
	exec("UPDATE schema_migrations SET min_compatible_version = 1 WHERE version = 3")
	check(nil)
	exec("UPDATE schema_migrations SET state = 'applying' WHERE version = 1")
	check(schema.RuntimeSchemaBehind)
	exec("UPDATE schema_migrations SET state = 'applied' WHERE version = 1")
	var original string
	must(t, db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version = 1").Scan(&original))
	exec("UPDATE schema_migrations SET name = '0001_renamed.sql' WHERE version = 1")
	check(schema.RuntimeSchemaBehind)
	exec("UPDATE schema_migrations SET name = '0001_baseline.sql', checksum = 'changed' WHERE version = 1")
	check(schema.RuntimeSchemaBehind)
	exec("UPDATE schema_migrations SET checksum = $1 WHERE version = 1", original)
	check(nil)

	for _, tc := range []struct{ service, role string }{
		{"identity", "aster_identity_api_runtime"},
		{"identity", "aster_identity_worker_runtime"},
		{"relay_v2", "aster_relay_v2_runtime"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			exec(`INSERT INTO runtime_active_grants
				SELECT $1, object_name, owner_service, permissions, task, 'initial', lock_column, 1, 0
				FROM runtime_active_grants WHERE role_name = 'aster_identity_runtime'`, tc.role)
			pool := openRole(t, tc.role)
			must(t, schema.CheckServiceRuntimeSchema(t.Context(), pool, tc.service))
			if err := schema.CheckRuntimeSchema(t.Context(), pool); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("shared startup accepted %s: %v", tc.role, err)
			}
			if err := schema.CheckServiceRuntimeSchema(t.Context(), pool, "project"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("other service accepted %s: %v", tc.role, err)
			}
			exec("UPDATE runtime_active_grants SET grants_version = 2, role_grants_checksum = 'expanded' WHERE role_name = $1", tc.role)
			must(t, schema.CheckServiceRuntimeSchema(t.Context(), pool, tc.service))
			exec("UPDATE runtime_active_grants SET min_compatible_grants_version = 1 WHERE role_name = $1", tc.role)
			if err := schema.CheckServiceRuntimeSchema(t.Context(), pool, tc.service); !errors.Is(err, schema.RuntimeSchemaUpgradeRequired) {
				t.Fatalf("v0 binary with min=1 for %s: %v", tc.role, err)
			}
		})
	}

	// The first query has already acquired its repeatable-read snapshot. Commit
	// the active manifest and an additional real ACL before the status query.
	exec("CREATE TABLE grant_probe (id int)")
	must(t, schema.CheckRuntimeSchema(ctx, shared))
	assertRuntimeMutationDenied(t, shared, "SELECT * FROM grant_probe")
	var namespace string
	must(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&namespace))
	tracer := &grantCommitTracer{commit: func() {
		exec(`BEGIN;
			UPDATE runtime_active_grants SET grants_version = 2, role_grants_checksum = 'expanded'
			WHERE role_name = 'aster_identity_runtime';
			INSERT INTO runtime_active_grants VALUES
				('aster_identity_runtime', 'grant_probe', 'identity', 's', '', 'expanded', NULL, 2, 1);
			GRANT SELECT ON grant_probe TO aster_identity_runtime;
			COMMIT`)
	}}
	config := pgfixture.ConnectionConfig(t, db)
	config.RuntimeParams["role"] = "aster_identity_runtime"
	config.RuntimeParams["search_path"] = pgx.Identifier{namespace}.Sanitize()
	config.Tracer = tracer
	pool := stdlib.OpenDB(*config)
	defer pool.Close()
	must(t, schema.CheckServiceRuntimeSchema(ctx, pool, "identity"))
	tracer.assertAttempts(t, 2)
	exec("REVOKE SELECT ON grant_probe FROM aster_identity_runtime")
	tracer.times = nil
	if err := schema.CheckServiceRuntimeSchema(ctx, pool, "identity"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("persistent ACL drift: %v", err)
	}
	tracer.assertAttempts(t, 4)
	exec("GRANT SELECT ON grant_probe TO aster_identity_runtime")
	exec("UPDATE runtime_active_grants SET min_compatible_grants_version = 2 WHERE role_name = 'aster_identity_runtime'")
	tracer.times = nil
	if err := schema.CheckServiceRuntimeSchema(ctx, pool, "identity"); !errors.Is(err, schema.RuntimeSchemaUpgradeRequired) {
		t.Fatalf("grants contract: %v", err)
	}
	tracer.assertAttempts(t, 1)
	exec("DELETE FROM runtime_active_grants WHERE role_name = 'aster_identity_runtime'")
	checkVersions(sql.NullInt64{})
	check(schema.RuntimeSchemaBehind)
}

func checkIncompleteGrants(t *testing.T, db, identity *sql.DB) {
	t.Helper()
	ctx := t.Context()
	exec := func(query string) {
		t.Helper()
		_, err := db.ExecContext(ctx, query)
		must(t, err)
	}
	reject := func(change string, want error) {
		t.Helper()
		if err := schema.CheckServiceRuntimeSchema(ctx, identity, "identity"); !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", change, err, want)
		}
	}
	const role = " WHERE role_name = 'aster_identity_runtime'"
	const oneObject = role + " AND object_name = 'record_comments'"
	const reset = `UPDATE runtime_active_grants a SET grants_version = 1,
		min_compatible_grants_version = 1, role_grants_checksum = g.grants_checksum
		FROM runtime_service_grants g WHERE a.role_name = 'aster_identity_runtime'
		AND g.role_name = a.role_name AND g.object_name = a.object_name`
	for _, field := range []string{
		"grants_version = 2", "grants_version = NULL",
		"role_grants_checksum = 'other'", "role_grants_checksum = NULL",
		"min_compatible_grants_version = 0", "min_compatible_grants_version = NULL",
	} {
		exec("UPDATE runtime_active_grants SET " + field + oneObject)
		reject(field, schema.RuntimeSchemaBehind)
		exec(reset)
	}
	exec("UPDATE runtime_active_grants SET role_grants_checksum = 'wrong'" + role)
	reject("wrong v1 digest", schema.RuntimeSchemaBehind)
	exec(reset)

	// A matching ACL for the remaining rows cannot prove completeness.
	exec("DELETE FROM runtime_active_grants" + oneObject)
	exec("REVOKE SELECT ON record_comments FROM aster_identity_runtime")
	reject("missing v1 object and ACL", schema.RuntimeSchemaBehind)
	exec("UPDATE runtime_active_grants SET grants_version = 2, role_grants_checksum = 'expanded'" + role)
	reject("missing required object and ACL in v2", schema.RuntimeSchemaBehind)
	exec(reset)
	exec(`INSERT INTO runtime_active_grants SELECT role_name, object_name, owner_service,
		permissions, task, grants_checksum, lock_column, 1, 1 FROM runtime_service_grants` + oneObject)
	exec("GRANT SELECT ON record_comments TO aster_identity_runtime")

	const lock = role + " AND object_name = 'projects'"
	exec("UPDATE runtime_active_grants SET lock_column = NULL" + lock)
	exec("REVOKE UPDATE(runtime_lock) ON projects FROM aster_identity_runtime")
	reject("missing lock grant and ACL", schema.RuntimeSchemaBehind)
	exec("UPDATE runtime_active_grants SET lock_column = 'runtime_lock'" + lock)
	exec("GRANT UPDATE(runtime_lock) ON projects TO aster_identity_runtime")
	exec("ALTER TABLE projects RENAME COLUMN runtime_lock TO missing_lock")
	reject("missing physical lock column", schema.RuntimeSchemaInsufficientPrivileges)
	exec("ALTER TABLE projects RENAME COLUMN missing_lock TO runtime_lock")
	must(t, schema.CheckServiceRuntimeSchema(ctx, identity, "identity"))
}

type grantCommitTracer struct {
	commit func()
	times  []time.Time
}

func (tr *grantCommitTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "runtime_schema_status") {
		tr.times = append(tr.times, time.Now())
		if tr.commit != nil {
			tr.commit()
			tr.commit = nil
		}
	}
	return ctx
}

func (*grantCommitTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *grantCommitTracer) assertAttempts(t *testing.T, want int) {
	t.Helper()
	if len(tr.times) != want {
		t.Fatalf("got %d status reads, want %d", len(tr.times), want)
	}
	for i := 1; i < want; i++ {
		if elapsed := tr.times[i].Sub(tr.times[i-1]); elapsed < time.Second {
			t.Fatalf("retry %d after %v, want at least 1s", i, elapsed)
		}
	}
}
