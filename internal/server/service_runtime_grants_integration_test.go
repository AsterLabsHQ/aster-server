package server_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestServiceRuntimeGrants(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	admin, err := sql.Open("pgx", os.Getenv("ONES_TEST_DATABASE_URL"))
	must(t, err)
	t.Cleanup(func() { must(t, admin.Close()) })
	_, err = admin.ExecContext(t.Context(), "SELECT pg_advisory_lock(49464612283)")
	must(t, err)
	block := runtimeProvisionBlock(t)
	seedRuntimeLockRows(t, db)

	t.Run("reject unregistered login", func(t *testing.T) {
		ctx := t.Context()
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		role := "unknown_" + pgfixture.RuntimeRoleName(t)
		_, err = tx.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+" LOGIN NOINHERIT")
		must(t, err)
		_, err = tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', current_schema(), true),
			set_config('ones.provision_runtime_role', $1, true)`, role)
		must(t, err)
		_, err = tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog")
		must(t, err)
		_, err = tx.ExecContext(ctx, block)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != "P0001" || !strings.Contains(postgres.Message, "unknown service runtime role") {
			t.Fatalf("expected unregistered role rejection, got %v", err)
		}
	})

	t.Run("reject unsafe lock columns before provisioning", func(t *testing.T) {
		ctx := t.Context()
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		exec := func(query string, args ...any) {
			t.Helper()
			_, err := tx.ExecContext(ctx, query, args...)
			must(t, err)
		}
		exec("CREATE ROLE aster_planning_runtime LOGIN NOINHERIT")
		exec(`SELECT set_config('ones.provision_app_schema', current_schema(), true),
			set_config('ones.provision_runtime_role', 'aster_planning_runtime', true)`)
		exec("CREATE TABLE lock_parent (id boolean PRIMARY KEY)")
		for _, change := range []string{
			"CREATE UNIQUE INDEX unsafe_lock ON platform_admins (runtime_lock)",
			"ALTER TABLE platform_admins RENAME COLUMN runtime_lock TO missing",
			"ALTER TABLE platform_admins ALTER COLUMN runtime_lock TYPE text USING runtime_lock::text",
			"ALTER TABLE platform_admins ALTER COLUMN runtime_lock SET DEFAULT false",
			"ALTER TABLE platform_admins DROP CONSTRAINT platform_admins_runtime_lock_check",
			"ALTER TABLE platform_admins DROP CONSTRAINT platform_admins_runtime_lock_check, ADD CHECK (runtime_lock IS NOT TRUE)",
			"ALTER TABLE platform_admins DROP CONSTRAINT platform_admins_runtime_lock_check, ADD CHECK (runtime_lock IS NULL) NOT VALID",
			"ALTER TABLE platform_admins ADD FOREIGN KEY (runtime_lock) REFERENCES lock_parent(id) NOT VALID",
		} {
			exec("SAVEPOINT unsafe")
			exec(change)
			exec("SET LOCAL search_path = pg_catalog")
			_, err := tx.ExecContext(ctx, block)
			var postgres *pgconn.PgError
			if !errors.As(err, &postgres) || postgres.Code != "P0001" || !strings.Contains(postgres.Message, "unsafe or missing runtime lock column") {
				t.Fatalf("%s: expected unsafe lock column, got %v", change, err)
			}
			exec("ROLLBACK TO SAVEPOINT unsafe")
			exec("RELEASE SAVEPOINT unsafe")
		}
	})

	for _, tc := range []struct {
		service, own, column, cross, denied string
	}{
		{"identity", "users", "id", "record_comments", "metric_boards"},
		{"project", "projects", "id", "applications", "application_management_audit"},
		{"workitem", "records", "id", "applications", "application_management_audit"},
		{"planning", "record_plan_drafts", "record_id", "applications", "application_management_audit"},
		{"insights", "project_views", "id", "applications", "application_management_audit"},
	} {
		t.Run(tc.service, func(t *testing.T) {
			ctx := t.Context()
			tx, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer tx.Rollback()
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := tx.ExecContext(ctx, query, args...)
				must(t, err)
			}
			role := "aster_" + tc.service + "_runtime"
			roleSQL := pgx.Identifier{role}.Sanitize()
			exec("CREATE ROLE " + roleSQL + " LOGIN NOINHERIT")
			exec(`SELECT set_config('ones.provision_app_schema', current_schema(), true),
				set_config('ones.provision_runtime_role', $1, true)`, role)
			provision := func() {
				t.Helper()
				exec("SET LOCAL search_path = pg_catalog")
				exec(block)
				exec(`SELECT set_config('search_path', quote_ident(current_setting('ones.provision_app_schema')), true)`)
			}
			check := func(want bool) {
				t.Helper()
				exec("SET LOCAL ROLE " + roleSQL)
				var effective string
				var ready bool
				must(t, tx.QueryRowContext(ctx, "SELECT current_user, privileges_ready FROM runtime_schema_status").Scan(&effective, &ready))
				if effective != role || ready != want {
					t.Fatalf("role=%s privileges_ready=%t, want %s %t", effective, ready, role, want)
				}
				exec("SET LOCAL ROLE NONE")
			}

			provision()
			check(true)
			exec("REVOKE SELECT ON " + tc.own + " FROM " + roleSQL)
			check(false)
			provision()
			check(true)
			exec("GRANT SELECT (tenant_id) ON " + tc.denied + " TO " + roleSQL)
			check(false)
			exec("GRANT INSERT ON " + tc.denied + " TO " + roleSQL)
			exec("GRANT EXECUTE ON FUNCTION set_core_entity_updated_at() TO " + roleSQL)
			provision()
			check(true)

			// Check all lock-only grants, including tables with INSERT/DELETE.
			var mismatches int
			must(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM runtime_service_grants g
				JOIN pg_class c ON c.relname::text = g.object_name AND c.relnamespace = current_schema()::regnamespace
				JOIN pg_attribute a ON a.attrelid = c.oid
				WHERE g.role_name = $1 AND g.permissions ~ 'l' AND g.permissions !~ 'u'
				AND a.attnum > 0 AND NOT a.attisdropped
				AND has_column_privilege(g.role_name::name, a.attrelid, a.attnum, 'UPDATE')
					IS DISTINCT FROM (a.attname::text = g.lock_column)`, role).Scan(&mismatches))
			if mismatches != 0 {
				t.Fatalf("%s has %d unexpected lock column grants", role, mismatches)
			}
			lockTables := runtimeLockTables(t, tx, role)
			auditCount := func() int {
				t.Helper()
				var count int
				must(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM user_account_audit_events").Scan(&count))
				return count
			}
			before := auditCount()
			exec("SET LOCAL ROLE " + roleSQL)
			for _, table := range slices.Sorted(maps.Keys(lockTables)) {
				t.Run(table, func(t *testing.T) {
					checkRuntimeLockRows(t, tx, table, lockTables[table])
				})
			}
			exec("SET LOCAL ROLE NONE")
			if auditCount() != before {
				t.Fatal("lock-only update changed the user lifecycle audit")
			}
			exec("SET LOCAL ROLE " + roleSQL)
			exec("SELECT * FROM " + tc.own + " WHERE false")
			exec("INSERT INTO " + tc.own + " (" + tc.column + ") SELECT " + tc.column + " FROM " + tc.own + " WHERE false")
			exec("UPDATE " + tc.own + " SET " + tc.column + " = " + tc.column + " WHERE false")
			exec("DELETE FROM " + tc.own + " WHERE false")
			exec("SELECT * FROM " + tc.cross + " WHERE false")
			if tc.service == "identity" {
				// Exercise a real invoker trigger after removing PUBLIC EXECUTE.
				const userID = "019b76da-a800-7afb-8cc7-19e3a0ae77ee"
				exec("INSERT INTO users(id, name) VALUES ($1, 'Runtime grant fixture')", userID)
				var action string
				must(t, tx.QueryRowContext(ctx, "SELECT action FROM user_account_audit_events WHERE user_id=$1", userID).Scan(&action))
				if action != "created" {
					t.Fatalf("expected account creation audit, got %q", action)
				}
			}
			var directExecute bool
			must(t, tx.QueryRowContext(ctx, `SELECT has_function_privilege('set_core_entity_updated_at()', 'EXECUTE')`).Scan(&directExecute))
			if directExecute {
				t.Fatal("unexpected EXECUTE on a trigger function after provisioning")
			}
			denied := []string{
				"UPDATE " + tc.cross + " SET id = id WHERE false",
				"DELETE FROM " + tc.cross + " WHERE false",
				"SELECT tenant_id FROM " + tc.denied,
				"INSERT INTO " + tc.denied + " (tenant_id) SELECT 'probe' WHERE false",
				"SELECT name FROM schema_migrations",
			}
			if tc.service == "identity" {
				exec("INSERT INTO application_management_audit (tenant_id) SELECT 'probe' WHERE false")
				denied = append(denied, "SELECT tenant_id FROM application_management_audit")
			} else {
				denied = append(denied, "INSERT INTO applications (tenant_id) SELECT 'probe' WHERE false")
			}
			if tc.service == "workitem" {
				denied = append(denied, "SELECT * FROM account_sessions WHERE false", "SELECT * FROM platform_admins WHERE false")
			}
			for _, query := range denied {
				expectRuntimeSQLError(t, tx, query, "42501")
			}
		})
	}

	t.Run("Go startup", func(t *testing.T) {
		checkServiceStartup(t, db, block)
	})
}

// Go startup begins its own transaction. Commit the fixture grants and use
// an independent pgx pool with the selected effective role for each login.
func checkServiceStartup(t *testing.T, db *sql.DB, provision string) {
	ctx := t.Context()
	var namespace string
	must(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&namespace))
	openRole := func(t *testing.T, role string) *sql.DB {
		t.Helper()
		roleSQL := pgx.Identifier{role}.Sanitize()
		_, err := db.ExecContext(ctx, "CREATE ROLE "+roleSQL+" LOGIN NOINHERIT")
		must(t, err)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := db.ExecContext(cleanup, "DROP OWNED BY "+roleSQL)
			must(t, err)
			_, err = db.ExecContext(cleanup, "DROP ROLE "+roleSQL)
			must(t, err)
		})
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', current_schema(), true),
			set_config('ones.provision_runtime_role', $1, true)`, role)
		must(t, err)
		_, err = tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog")
		must(t, err)
		_, err = tx.ExecContext(ctx, provision)
		must(t, err)
		must(t, tx.Commit())
		config := pgfixture.ConnectionConfig(t, db)
		config.RuntimeParams["role"] = role
		config.RuntimeParams["search_path"] = pgx.Identifier{namespace}.Sanitize()
		runtime := stdlib.OpenDB(*config)
		t.Cleanup(func() { must(t, runtime.Close()) })
		var actual string
		must(t, runtime.QueryRowContext(ctx, "SELECT current_user").Scan(&actual))
		if actual != role {
			t.Fatalf("current user %s, want %s", actual, role)
		}
		return runtime
	}
	services := []string{"identity", "project", "workitem", "planning", "insights"}
	shared := openRole(t, "aster_runtime")
	legacy := openRole(t, pgfixture.RuntimeRoleName(t))
	must(t, schema.CheckRuntimeSchema(ctx, legacy))
	must(t, schema.CheckRuntimeSchema(ctx, shared))
	must(t, schema.CheckRuntimeSchema(ctx, db))
	pools := make(map[string]*sql.DB)
	for _, service := range services {
		pools[service] = openRole(t, "aster_"+service+"_runtime")
	}
	relay := openRole(t, "aster_relay_runtime")
	t.Run("message inbox privileges", func(t *testing.T) {
		check := func(pool *sql.DB, collector bool) {
			t.Helper()
			var role string
			var ok bool
			must(t, pool.QueryRowContext(t.Context(), `SELECT current_user, bool_and(
				has_table_privilege(rel, 'SELECT') = ($1 AND rel = 'message_quarantine')
				AND has_any_column_privilege(rel, 'SELECT') = ($1 AND rel = 'message_quarantine')
				AND NOT has_any_column_privilege(rel, 'INSERT, UPDATE')
				AND NOT has_table_privilege(rel, 'DELETE, TRUNCATE'))
				FROM unnest(ARRAY['message_inbox_streams', 'message_inbox', 'message_offsets',
					'message_quarantine']) AS rel`, collector).Scan(&role, &ok))
			if !ok {
				t.Fatalf("unexpected message inbox permissions for %s", role)
			}
		}
		check(relay, true)
		check(shared, false)
		assertRuntimeMutationDenied(t, shared, "SELECT * FROM message_quarantine")
		check(legacy, false)
		for _, service := range services {
			check(pools[service], false)
		}
	})
	for i, service := range services {
		t.Run(service, func(t *testing.T) {
			role := "aster_" + service + "_runtime"
			runtime := pools[service]
			other := services[(i+1)%len(services)]
			check := func(pool *sql.DB, name string, want error) {
				t.Helper()
				if err := schema.CheckServiceRuntimeSchema(ctx, pool, name); !errors.Is(err, want) {
					t.Fatalf("startup for %s: got %v, want %v", name, err, want)
				}
			}
			check(runtime, service, nil)
			if err := schema.CheckRuntimeSchema(ctx, runtime); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("full startup with %s: %v", role, err)
			}
			check(runtime, other, schema.RuntimeSchemaInsufficientPrivileges)
			check(legacy, service, schema.RuntimeSchemaInsufficientPrivileges)
			check(shared, service, nil)

			// Simulate another version of this role's manifest while retaining
			// the real status projection and all effective grants.
			var digest string
			must(t, db.QueryRowContext(ctx, "SELECT role_grants_checksum FROM runtime_active_grants WHERE role_name=$1 LIMIT 1", role).Scan(&digest))
			const change = "UPDATE runtime_active_grants SET role_grants_checksum=$1 WHERE role_name=$2"
			_, err := db.ExecContext(ctx, change, "stale", role)
			must(t, err)
			check(runtime, service, schema.RuntimeSchemaBehind)
			check(pools[other], other, nil)
			check(shared, service, nil)
			_, err = db.ExecContext(ctx, change, digest, role)
			must(t, err)
			check(runtime, service, nil)
			_, err = db.ExecContext(ctx, "ALTER VIEW runtime_schema_status RENAME COLUMN role_grants_checksum TO old_checksum")
			must(t, err)
			check(runtime, service, schema.RuntimeSchemaBehind)
			check(shared, service, schema.RuntimeSchemaBehind)
			_, err = db.ExecContext(ctx, "ALTER VIEW runtime_schema_status RENAME COLUMN old_checksum TO role_grants_checksum")
			must(t, err)
		})
	}

	t.Run("old baseline requires database rebuild", func(t *testing.T) {
		ctx := t.Context()
		var original string
		must(t, db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version=1").Scan(&original))
		t.Cleanup(func() {
			_, err := db.ExecContext(context.Background(), "UPDATE schema_migrations SET checksum = $1 WHERE version=1", original)
			must(t, err)
		})
		// Keep the real role checksums and grants so only the baseline differs.
		_, err := db.ExecContext(ctx, `UPDATE schema_migrations SET checksum = repeat('0', 64)
			WHERE name = '0001_baseline.sql'`)
		must(t, err)
		if err := schema.Migrate(ctx, db); !errors.Is(err, schema.RuntimeSchemaBehind) {
			t.Fatalf("migration with old baseline: %v", err)
		}
		check := func(name string, err error) {
			t.Helper()
			if !errors.Is(err, schema.RuntimeSchemaBehind) || !strings.Contains(err.Error(), "rebuild the database") {
				t.Errorf("%s startup with old baseline: expected RuntimeSchemaBehind with rebuild instructions, got %v", name, err)
			}
		}
		check("shared", schema.CheckRuntimeSchema(ctx, shared))
		for _, service := range services {
			check(service, schema.CheckServiceRuntimeSchema(ctx, pools[service], service))
		}
	})
	t.Run("versioned runtime status", func(t *testing.T) {
		checkVersionedRuntime(t, db, shared, pools["identity"], pools["insights"], relay, openRole)
	})
}

func runtimeProvisionBlock(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("../../deploy/postgres/provision-runtime.sql")
	must(t, err)
	// Run the deployment block without psql's transaction wrapper. Role creation
	// and ACL changes in the SQL-only subtests stay uncommitted.
	const start, end = "DO $provision$", "$provision$;"
	_, rest, found := strings.Cut(string(script), start)
	body, _, complete := strings.Cut(rest, end)
	if !found || !complete {
		t.Fatal("missing deployment provisioning block")
	}
	return start + body + end
}
