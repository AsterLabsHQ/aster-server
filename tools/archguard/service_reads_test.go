package archguard

import (
	"reflect"
	"strings"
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
	db.QueryRow("SELECT member_id FROM public.space_effective_members")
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
	}, Views: []archmap.SQLView{
		{Name: "space_effective_members", Reads: []string{"active_spaces"}, Calls: []string{"visible"}},
		{Name: "active_spaces", Reads: []string{"tenant_members"}},
	}, Functions: []archmap.SQLFunction{{Name: "visible", Reads: []string{"users"}}}}
	_, listed, err := listPackagesFor(t.Context(), root, serviceTarget)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadProduction(t.Context(), root, listed)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := serviceReads(root, module, managed, loaded, inventory)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]bool{
		"internal/data/schema":         {"tenant_members": true},
		"internal/data/authzsql":       {"users": true},
		"internal/data/query/workitem": {"projects": true, "tenant_members": true, "users": true},
	}
	if !reflect.DeepEqual(reads, want) {
		t.Fatalf("service reads = %v, want %v", reads, want)
	}
}

func TestAuthzRejectsDynamicRelations(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/authzsql/predicate.go", `package authzsql
import "fmt"
func formatted(tbl string) string { return fmt.Sprintf("SELECT 1 FROM %s", tbl) }
func concat(tbl string) string { return "SELECT 1 FROM public.tenant_" + tbl }
func join(tbl string) string { return "SELECT 1 FROM users JOIN " + tbl + " USING (id)" }
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, archmap.SQLInventory{})
	for _, line := range []string{"3", "4", "5"} {
		if err == nil || !strings.Contains(err.Error(), "predicate.go:"+line+": authzsql template: dynamic SQL relation") {
			t.Fatalf("expected dynamic relation at line %s, got %v", line, err)
		}
	}
}
