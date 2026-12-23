package schema

import (
	"strings"
	"testing"
)

func TestInternalACLBeforeRuntimeProvisionOnPostgres(t *testing.T) {
	f := openUpgradeFixtureWithRoles(t, nil)
	reject := func(table string) {
		t.Helper()
		err := Migrate(t.Context(), f.db)
		if err == nil || !strings.Contains(err.Error(), "PUBLIC has privileges on internal table "+table) {
			t.Fatalf("expected PUBLIC access to %s to block migration, got %v", table, err)
		}
	}

	// The deployment creates the runtime logins only after migrating.
	defaults := "ALTER DEFAULT PRIVILEGES IN SCHEMA " + f.namespace
	f.exec(defaults + " GRANT SELECT ON TABLES TO PUBLIC")
	reject("schema_migrations")
	f.assert(`SELECT to_regclass('schema_migrations') IS NULL AND to_regclass('runtime_active_grants') IS NULL`)
	f.exec(defaults + " REVOKE SELECT ON TABLES FROM PUBLIC")
	if err := Migrate(t.Context(), f.db); err != nil {
		t.Fatal(err)
	}

	f.exec("GRANT SELECT(name) ON schema_migrations TO PUBLIC")
	reject("schema_migrations")
	f.exec("REVOKE SELECT(name) ON schema_migrations FROM PUBLIC")
	f.exec("GRANT UPDATE(permissions) ON runtime_active_grants TO PUBLIC")
	reject("runtime_active_grants")
}
