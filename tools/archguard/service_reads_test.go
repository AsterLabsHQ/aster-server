package archguard

import (
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestServiceReadsAtTypedSQLSites(t *testing.T) {
	root := t.TempDir()
	const module = "github.com/AsterLabsHQ/aster-server"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/schema/migrate.go", `package schema
import (
	"context"
	"database/sql"
)
func ensureFixtureTenantAdmin(ctx context.Context, tx *sql.Tx) {
	tx.ExecContext(ctx, "INSERT INTO tenant_admins (tenant_id, member_id, role) SELECT tenant_id, id, 'owner' FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3 AND disabled_at IS NULL ON CONFLICT DO NOTHING", "tenant", "member", "user")
}
`)
	writePackageFixture(t, root, "internal/data/authzsql/predicate.go", `package authzsql
func RowVisible() string {
	return "EXISTS (SELECT 1 FR" + "OM users)"
}
`)
	writePackageFixture(t, root, "internal/data/query/workitem/query.go", `package workitem
import (
	"database/sql"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)
const unused = "SELECT id FROM users"
func query(db *sql.DB) *sql.Row {
	stmt := "WITH candidates AS (SELECT id FROM public.projects) SELECT id FROM candidates WHERE " + authzsql.RowVisible()
	return db.QueryRow(stmt)
}
`)
	managed := []ManagedPackage{
		{ImportPath: schemaImport, SQLMode: SQLOwned, Owner: "platform"},
		{ImportPath: authzSQLImport, SQLMode: SQLForbidden},
		{ImportPath: module + "/internal/data/query/workitem", SQLMode: SQLReadOnly},
	}
	inventory := archmap.SQLInventory{Tables: []archmap.SQLTable{
		{Name: "tenant_members", Owner: "identity"},
		{Name: "users", Owner: "identity"}, {Name: "projects", Owner: "definition"},
	}}
	reads, err := serviceReads(t.Context(), root, module, managed, inventory)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]bool{
		"internal/data/schema":         {"tenant_members": true},
		"internal/data/authzsql":       {"users": true},
		"internal/data/query/workitem": {"projects": true},
	}
	if !reflect.DeepEqual(reads, want) {
		t.Fatalf("service reads = %v, want %v", reads, want)
	}
}
