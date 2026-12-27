package archmap

import (
	"strings"
	"testing"
)

func TestReadinessSQL(t *testing.T) {
	const view = `CREATE OR REPLACE VIEW runtime_schema_status WITH (security_barrier=true) AS
        WITH ledger AS (SELECT checksum FROM schema_migrations)
        SELECT current_user, checksum FROM ledger;`
	root := t.TempDir()
	check := func(source string) error {
		t.Helper()
		writeMigrationFixture(t, root, readinessSQL, source)
		return checkReadiness(root, map[string]bool{"change_owner": true, "nextval": true})
	}
	if err := check("-- DELETE FROM users;\r\n" + view); err != nil {
		t.Fatal(err)
	}
	const helper = "CREATE VIEW runtime_object_privileges AS SELECT oid FROM pg_catalog.pg_roles;"
	if err := check(helper + strings.Replace(view, "FROM ledger;", "FROM ledger CROSS JOIN runtime_object_privileges;", 1)); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"-- CREATE VIEW runtime_schema_status AS SELECT 1",
		view + view,
		view + "DELETE FROM users;",
		view + "CREATE VIEW other AS SELECT 1;",
		strings.Replace(view, "FROM ledger;", "FROM ledger CROSS JOIN users;", 1),
		strings.Replace(view, "FROM ledger;", "FROM ledger CROSS JOIN runtime_object_privileges;", 1),
		strings.Replace(view, "FROM schema_migrations)", "FROM schema_migrations FOR UPDATE)", 1),
		strings.Replace(helper, "pg_catalog.pg_roles", "users", 1) + view,
		view + "DO $$ BEGIN NULL; END $$;",
		strings.Replace(view, "schema_migrations", "users", 1),
		strings.Replace(view, "current_user", "'current_user'", 1),
		strings.Replace(view, "SELECT checksum FROM", "DELETE FROM", 1),
		strings.Replace(view, "SELECT current_user", "SELECT change_owner(), current_user", 1),
		strings.Replace(view, "SELECT current_user", "SELECT pg_catalog.nextval('n'), current_user", 1),
	} {
		if err := check(sql); err == nil || !strings.Contains(err.Error(), readinessSQL) {
			t.Errorf("expected readiness SQL rejection for %q, got %v", sql, err)
		}
	}
}
