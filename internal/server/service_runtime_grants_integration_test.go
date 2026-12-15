//go:build integration

package server_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestServiceRuntimeGrants(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	script, err := os.ReadFile("../../deploy/postgres/provision-runtime.sql")
	must(t, err)
	// Run the deployment block without psql's transaction wrapper. Role creation
	// and all ACL changes stay uncommitted, even when an assertion fails.
	const start, end = "DO $provision$", "$provision$;"
	_, rest, found := strings.Cut(string(script), start)
	body, _, complete := strings.Cut(rest, end)
	if !found || !complete {
		t.Fatal("missing deployment provisioning block")
	}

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
		_, err = tx.ExecContext(ctx, start+body+end)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != "P0001" || !strings.Contains(postgres.Message, "unknown service runtime role") {
			t.Fatalf("expected unregistered role rejection, got %v", err)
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
				exec(start + body + end)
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
			exec("SELECT 1 FROM application_installations WHERE false FOR SHARE")
			var directExecute bool
			must(t, tx.QueryRowContext(ctx, `SELECT has_function_privilege('set_core_entity_updated_at()', 'EXECUTE')`).Scan(&directExecute))
			if directExecute {
				t.Fatal("unexpected EXECUTE on a trigger function after provisioning")
			}
			denied := []string{
				"SELECT tenant_id FROM " + tc.denied,
				"INSERT INTO " + tc.denied + " (tenant_id) SELECT 'probe' WHERE false",
				"SELECT name FROM schema_migrations",
			}
			if tc.service == "identity" {
				exec("INSERT INTO application_management_audit (tenant_id) SELECT 'probe' WHERE false")
				denied = append(denied, "SELECT tenant_id FROM application_management_audit")
			} else {
				denied = append(denied, "INSERT INTO applications (tenant_id) SELECT 'probe' WHERE false",
					"UPDATE application_installations SET application_id = application_id WHERE false")
			}
			for _, query := range denied {
				exec("SAVEPOINT denied")
				_, err := tx.ExecContext(ctx, query)
				var postgres *pgconn.PgError
				if !errors.As(err, &postgres) || postgres.Code != "42501" {
					t.Fatalf("expected permission denial for %s, got %v", query, err)
				}
				exec("ROLLBACK TO SAVEPOINT denied")
				exec("RELEASE SAVEPOINT denied")
			}
		})
	}
}
