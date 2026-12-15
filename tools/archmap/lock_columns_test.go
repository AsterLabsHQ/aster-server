package archmap

import (
	"strings"
	"testing"
)

func TestLockColumnPolicy(t *testing.T) {
	inventory, err := InspectServiceSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ table, column string }{
		{"platform_admins", "user_id"}, {"account_sessions", "digest"},
		{"tenant_admins", "tenant_id"}, {"agent_runtimes", "key_digest"},
		{"project_members", "role"}, {"account_sessions", "expires_at"},
		{"account_sessions", "created_at"}, {"users", "api_token"},
		{"users", "secret"}, {"users", "password_hash"}, {"users", ""},
	} {
		if err := inventory.validateLockColumn(tc.table, tc.column); err == nil {
			t.Errorf("accepted %s.%s", tc.table, tc.column)
		}
	}
	for _, ddl := range []string{
		"CREATE TABLE t (updated_at timestamptz PRIMARY KEY)",
		"CREATE TABLE t (updated_at timestamptz UNIQUE)",
		"CREATE TABLE t (updated_at timestamptz REFERENCES parent(id))",
		"CREATE TABLE t (updated_at timestamp, UNIQUE (id, updated_at))",
		"ALTER TABLE t ADD COLUMN IF NOT EXISTS updated_at timestamptz UNIQUE",
		"ALTER TABLE t ADD COLUMN updated_at timestamp PRIMARY KEY",
		"ALTER TABLE t ADD updated_at timestamp REFERENCES parent(id)",
		"ALTER TABLE t ADD CONSTRAINT pk PRIMARY KEY (updated_at, id)",
		"ALTER TABLE t ADD FOREIGN KEY (updated_at) REFERENCES parent(id)",
		"CREATE UNIQUE INDEX idx ON t (updated_at)",
	} {
		tokens, err := tokenizeSQL(ddl, 1)
		if err != nil {
			t.Fatal(err)
		}
		inventory.lockTables["users"] = append(inventory.lockTables["users"], sqlDefinition{tokens: tokens, start: 3})
		if err := inventory.validateLockColumn("users", "updated_at"); err == nil {
			t.Errorf("accepted key column in %s", ddl)
		}
		inventory.lockTables["users"] = inventory.lockTables["users"][:len(inventory.lockTables["users"])-1]
	}
	generate := func(column string) (string, error) {
		inventory.LockColumns = map[string]string{"users": column}
		var b GrantReports
		err := WriteServiceGrants(&b, inventory, map[string]string{"users": "identity"},
			map[string]RuntimeSQL{"project": {Locks: []string{"users"}}},
			map[string]ExceptionTasks{"project": {Locks: map[string]string{"identity": "L1"}}})
		return b.SQL.String(), err
	}
	if _, err := generate(""); err == nil {
		t.Fatal("missing registration allowed")
	}
	old, err := generate("updated_at")
	if err != nil {
		t.Fatal(err)
	}
	next, err := generate("created_at")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Split(old, "$checksums$")[1] == strings.Split(next, "$checksums$")[1] {
		t.Fatal("changing the lock column must change the account checksum")
	}
	if err := CheckServiceGrants([]byte(old), []byte(next)); err == nil || !strings.Contains(err.Error(), "UPDATE (created_at) users") {
		t.Fatalf("missing column grant diff: %v", err)
	}
}
