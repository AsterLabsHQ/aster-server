package archmap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadinessSQL(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("../..", readinessSQL))
	if err != nil {
		t.Fatal(err)
	}
	views := strings.ReplaceAll(string(raw), "\r\n", "\n")
	root := t.TempDir()
	check := func(source string) error {
		t.Helper()
		writeMigrationFixture(t, root, readinessSQL, source)
		return checkReadiness(root, map[string]bool{"change_owner": true, "nextval": true})
	}
	if err := check("-- DELETE FROM users;\r\n" + strings.ReplaceAll(views, "JOIN pg_roles", "JOIN pg_catalog.pg_roles")); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{
		views,
		"DELETE FROM users;",
		"CREATE VIEW other AS SELECT 1;",
		"DO $$ BEGIN NULL; END $$;",
	} {
		if err := check(views + "\n" + extra); err == nil || !strings.Contains(err.Error(), readinessSQL) {
			t.Errorf("accepted extra statement: %v", err)
		}
	}
	for _, tc := range []struct{ from, to string }{
		{"FROM pg_attribute", "FROM users"},
		{"FROM pg_index", "FROM pg_constraint"},
		{"FROM pg_constraint", "FROM pg_index"},
		{"FROM runtime_grant_projection", "FROM runtime_object_privileges"},
		{"FROM runtime_grant_projection", "FROM runtime_grant_projection CROSS JOIN runtime_grant_checksums"},
		{"FROM schema_migrations\n", "FROM users\n"},
		{"FROM schema_migrations\n", "FROM schema_migrations FOR UPDATE\n"},
		{"FROM ledger CROSS JOIN", "FROM ledger CROSS JOIN users CROSS JOIN"},
		{"JOIN runtime_grant_checksums", "JOIN other.runtime_grant_checksums"},
		{"JOIN runtime_grant_checksums", "JOIN runtime_service_grants"},
		{"security_barrier=true", "security_barrier=false"},
		{"security_invoker=false", "security_invoker=true"},
		{"current_user", "'current_user'"},
		{"WITH ledger AS (", "WITH changed AS (DELETE FROM schema_migrations RETURNING *), ledger AS ("},
		{"FROM ledger CROSS JOIN", "INTO unwanted FROM ledger CROSS JOIN"},
		{"SELECT EXISTS (", "SELECT change_owner(), EXISTS ("},
		{"SELECT EXISTS (", "SELECT pg_catalog.nextval('n'), EXISTS ("},
	} {
		changed := strings.ReplaceAll(views, tc.from, tc.to)
		if changed == views {
			t.Fatalf("missing readiness fixture fragment %q", tc.from)
		}
		if err := check(changed); err == nil || !strings.Contains(err.Error(), readinessSQL) {
			t.Errorf("expected rejection for %q: %v", tc.to, err)
		}
	}
	projection, rest, found := strings.Cut(views, "CREATE OR REPLACE VIEW runtime_object_privileges")
	if !found {
		t.Fatal("missing privilege view")
	}
	rest = "CREATE OR REPLACE VIEW runtime_object_privileges" + rest
	for _, incomplete := range []string{"-- CREATE VIEW runtime_schema_status AS SELECT 1", projection, rest, rest + "\n" + projection} {
		if err := check(incomplete); err == nil {
			t.Error("accepted incomplete or out-of-order readiness views")
		}
	}
}
