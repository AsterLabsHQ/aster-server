package archmap

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

const lockColumnDDL = "runtime_lock boolean CHECK (runtime_lock IS NULL)"

func lockDefinition(t *testing.T, ddl string) sqlDefinition {
	t.Helper()
	tokens, err := tokenizeSQL(ddl, 1)
	if err != nil {
		t.Fatal(err)
	}
	name, start := sqlNameAt(tokens, 2)
	return sqlDefinition{name: name, file: ActiveBaselineSQL, tokens: tokens, start: start}
}

func TestLockColumnPolicy(t *testing.T) {
	inventory, err := InspectServiceSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ table, column string }{
		{"platform_admins", "user_id"}, {"account_sessions", "digest"},
		{"tenant_admins", "tenant_id"}, {"agent_runtimes", "key_digest"},
		{"project_members", "role"}, {"account_sessions", "expires_at"},
		{"account_sessions", "authenticated_at"}, {"agent_runtimes", "last_seen_at"},
		{"file_objects", "created_at"}, {"platform_admins", "granted_at"},
		{"users", "updated_at"}, {"users", "password_hash"}, {"users", ""},
		{"audit_events", "runtime_lock"}, {"unknown", "runtime_lock"},
	} {
		if err := inventory.validateLockColumn(tc.table, tc.column); err == nil {
			t.Errorf("accepted %s.%s", tc.table, tc.column)
		}
	}
	inventory.LockColumns = map[string]string{"users": "runtime_lock"}
	var b GrantReports
	err = WriteServiceGrants(&b, inventory, map[string]string{"users": "identity"},
		map[string]RuntimeSQL{"project": {Locks: []string{"users"}}},
		map[string]ExceptionTasks{"project": {Locks: map[string]string{"identity": "L1"}}})
	if err != nil {
		t.Fatal(err)
	}
	next := b.SQL.String()
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("runtime_schema_status\x00s\x00users\x00sl\x00runtime_lock\x00")))
	if !strings.Contains(next, want) {
		t.Fatalf("missing account checksum for the dedicated lock column: %s", next)
	}
	old := strings.ReplaceAll(next, "'runtime_lock'", "'updated_at'")
	if err := CheckServiceGrants([]byte(old), []byte(next)); err == nil || !strings.Contains(err.Error(), "UPDATE (runtime_lock) users") {
		t.Fatalf("missing column grant diff: %v", err)
	}
}

func TestLockColumnBaseline(t *testing.T) {
	inventory := SQLInventory{Tables: []SQLTable{{Name: "users"}}, lockTables: map[string][]sqlDefinition{}}
	valid := lockDefinition(t, "CREATE TABLE users (id int, "+lockColumnDDL+")")
	if err := inventory.validateLockColumn("users", "runtime_lock"); err == nil {
		t.Fatal("accepted registration without a baseline column")
	}
	inventory.lockTables["users"] = []sqlDefinition{valid}
	if err := inventory.validateLockColumn("users", "runtime_lock"); err != nil {
		t.Fatal(err)
	}
	inventory.lockTables["users"][0].file = ServiceGrantsFile
	if err := inventory.validateLockColumn("users", "runtime_lock"); err == nil {
		t.Fatal("accepted column outside the baseline")
	}
	for _, ddl := range []string{
		"ALTER TABLE users ADD COLUMN " + lockColumnDDL,
		"CREATE TABLE other.users (" + lockColumnDDL + ")",
		"CREATE TABLE users (runtime_lock timestamp CHECK (runtime_lock IS NULL))",
		"CREATE TABLE users (runtime_lock boolean)",
		"CREATE TABLE users (runtime_lock boolean CHECK (runtime_lock IS NOT NULL))",
		"CREATE TABLE users (runtime_lock boolean CHECK (updated_at IS NULL))",
		"CREATE TABLE users (runtime_lock boolean CHECK (runtime_lock IS NULL OR TRUE))",
		"CREATE TABLE users (" + lockColumnDDL + " UNIQUE)",
		"CREATE TABLE users (" + lockColumnDDL + " DEFAULT NULL)",
		"CREATE TABLE users (" + lockColumnDDL + ", PRIMARY KEY (runtime_lock))",
		"CREATE TABLE users (" + lockColumnDDL + ", " + lockColumnDDL + ")",
	} {
		inventory.lockTables["users"] = []sqlDefinition{lockDefinition(t, ddl)}
		if err := inventory.validateLockColumn("users", "runtime_lock"); err == nil {
			t.Errorf("accepted %s", ddl)
		}
	}
	for _, ddl := range []string{
		"ALTER TABLE users ADD COLUMN " + lockColumnDDL,
		"ALTER TABLE users ALTER COLUMN runtime_lock TYPE text",
		"ALTER TABLE users DROP CONSTRAINT users_runtime_lock_check",
		"ALTER TABLE users ADD PRIMARY KEY (runtime_lock)",
		"ALTER TABLE users ADD FOREIGN KEY (runtime_lock) REFERENCES parent(id)",
		"CREATE UNIQUE INDEX idx ON users(runtime_lock)",
	} {
		inventory.lockTables["users"] = []sqlDefinition{valid, lockDefinition(t, ddl)}
		if err := inventory.validateLockColumn("users", "runtime_lock"); err == nil {
			t.Errorf("accepted subsequent %s", ddl)
		}
	}
}
