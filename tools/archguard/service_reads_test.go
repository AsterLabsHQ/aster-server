package archguard

import (
	"path/filepath"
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
import "fmt"
const UsedSQL = "SELECT 1 FROM grants"
const UnusedSQL = "SELECT 1 FROM %s"
func message(name string) string { return fmt.Sprintf("invalid table %q", name) }
func diagnostic(name string) error {
	msg := "invalid table %q"
	_ = struct{ text string }{text: "invalid table %q"}
	if name == "" { panic(fmt.Sprintf("unknown table %s", name)) }
	if name == "bad" { panic(message(name)) }
	return fmt.Errorf(msg, name)
}
func project(col string) string {
	return "SELECT substring(" + col + " FROM 1 FOR 3) FROM users"
}
func tags() string {
	return "SELECT 1 FROM records r JOIN projects p ON p.tags && ARRAY['a', 'b']"
}
func RowVisible() string {
	return membership()
}
`)
	writePackageFixture(t, root, "internal/data/authzsql/helper.go", `package authzsql
func membership() string { return "EXISTS (SELECT 1 FR" + "OM members)" }
`)
	writePackageFixture(t, root, "internal/data/query/workitem/constants.go", `package workitem
import "github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
const grantQuery = authzsql.UsedSQL
const unusedQuery = authzsql.UnusedSQL
`)
	writePackageFixture(t, root, "internal/data/query/workitem/query.go", `package workitem
import (
	"database/sql"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)
const unused = "SELECT id FROM users"
func query(db *sql.DB) *sql.Row {
	db.QueryRow("SELECT member_id FROM db.public.space_effective_members")
	db.QueryRow("SELECT id FROM db.public.accounts")
	access := grantQuery + " WHERE active"
	db.QueryRow(access)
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
		{Name: "accounts", Owner: "identity"}, {Name: "grants", Owner: "identity"},
		{Name: "records", Owner: "workitem"}, {Name: "members", Owner: "identity"},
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
		"internal/data/authzsql":       {"members": true, "users": true, "records": true, "projects": true, "grants": true},
		"internal/data/query/workitem": {"projects": true, "tenant_members": true, "users": true, "accounts": true, "grants": true},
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
func local(tbl string) string { p := "SELECT 1 FROM tenant_"; return p + tbl }
func nested(tbl string) string { var p = "SELECT 1 FROM "; q := p + tbl; return "(" + q + ")" }
func formatLocal(tbl string) string { p := "SELECT 1 FROM tenant_%s"; return fmt.Sprintf(p, tbl) }
func changed(tbl string) string { s := "SELECT 1 FROM " + tbl; s += " WHERE true"; return s }
func assigned(tbl string) string { var s string; s = "SELECT 1 FROM " + tbl; return s }
type Value struct{ text string }
func field(tbl string) Value { var v Value; v.text = "SELECT 1 FROM " + tbl; return v }
func literal(tbl string) Value { return Value{text: "SELECT 1 FROM " + tbl} }
func named(tbl string) (s string) { s = "SELECT 1 FROM " + tbl; return }
func positional(tbl string) Value { return Value{"SELECT 1 FROM " + tbl} }
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, archmap.SQLInventory{})
	for _, line := range []string{"3", "4", "5", "6", "7", "8", "9", "10", "12", "13", "14", "15"} {
		if err == nil || !strings.Contains(err.Error(), "predicate.go:"+line+": authzsql template: dynamic SQL relation") {
			t.Fatalf("expected dynamic relation at line %s, got %v", line, err)
		}
	}
}

func TestAuthzProductionTemplates(t *testing.T) {
	root := filepath.Join("..", "..")
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	// Include ActionPolicy's switch and the JSON key appended to Column.
	inventory := archmap.SQLInventory{Tables: []archmap.SQLTable{{Name: "entity_types", Owner: "definition"}}}
	reads, err := serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if !reads[authzSQLImport]["entity_types"] {
		t.Fatalf("missing entity_types in %v", reads)
	}
}

func TestAuthzStaticTemplates(t *testing.T) {
	root := t.TempDir()
	const module = "github.com/AsterLabsHQ/aster-server"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/authzsql/predicate.go", `package authzsql
import (
	"fmt"
	"log"
	"strings"
)
func RowVisible(a string) string {
	return strings.Join([]string{a, "EXISTS (SELECT 1 FROM records)"}, " AND ")
}
func joined() string {
	return strings.Join([]string{"SELECT 1 FR", "OM tenant_", "members"}, "")
}
func separator() string { return strings.Join([]string{"SELECT 1", "projects"}, " FROM ") }
func formatted() string { return fmt.Sprintf("SELECT 1 FROM %[1]s", "accounts") }
func fromHelper() string { return prefix() + "grants" }
func local() string {
	s := "SELECT 1 FROM user_"
	s += "roles"
	return s
}
func named() (s string) {
	s = "SELECT 1 FR"
	s += "OM team_"
	s += "members"
	return
}
type Value struct { text string }
func Column() Value { return Value{text: "r.action_policy"} }
func field() Value {
	var v Value
	v.text = "SELECT 1 FROM "
	v.text += "field_sources"
	return v
}
func keyword(change bool) string {
	op := "FROM"
	if change { op = "JOIN" }
	return "SELECT 1 " + op + " branches"
}
func ActionPolicy(change bool) Value {
	key := "export"
	if change { key = "update" }
	policy := Column()
	policy.text += "->'" + key + "'"
	return policy
}
func other() { _ = []string{"SELECT 1 FROM fallback_table"} }
func detail() string { return "SELECT 1 FROM details" }
func diagnostic(name string) error {
	msg := "SELECT 1 FROM messages"
	log.Print(msg)
	if name == "bad" { panic(detail()) }
	log.Printf("SELECT 1 FROM logs WHERE name = %q", name)
	if name == "" { panic("SELECT 1 FROM panics") }
	return fmt.Errorf("SELECT 1 FROM errors WHERE name = %q", name)
}
`)
	writePackageFixture(t, root, "internal/data/authzsql/helper.go", `package authzsql
func prefix() string { return "SELECT 1 FROM role_" }
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"records": true, "tenant_members": true, "projects": true, "accounts": true,
		"role_grants": true, "user_roles": true, "team_members": true, "fallback_table": true,
		"branches": true, "field_sources": true,
	}
	var inventory archmap.SQLInventory
	for name := range want {
		inventory.Tables = append(inventory.Tables, archmap.SQLTable{Name: name, Owner: "identity"})
	}
	for _, name := range []string{"logs", "panics", "errors", "messages", "details"} {
		inventory.Tables = append(inventory.Tables, archmap.SQLTable{Name: name, Owner: "identity"})
	}
	reads, err := serviceReads(root, module, []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if got := reads["internal/data/authzsql"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("authzsql reads = %v, want %v", got, want)
	}
}

func TestAuthzUnresolvedTemplates(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	// Load the package once, but require a separate diagnostic for every source.
	cases := []struct{ name, source string }{
		{"named_append", `func namedAppend(tbl string) (s string) { s = "SELECT 1 FROM tenant_"; s += tbl; return }`},
		{"named_concat", `func namedConcat(tbl string) (s string) { s = "SELECT 1 FROM tenant_"; return s + tbl }`},
		{"local_append", `func local(tbl string) string { s := "SELECT 1 FROM tenant_"; s += tbl; return s }`},
		{"field_append", `type Value struct{ text string }
func field(tbl string) Value { var v Value; v.text = "SELECT 1 FROM tenant_"; v.text += tbl; return v }`},
		{"helper", `func helper(build func() string) string { return build() }
func RowVisible(build func() string) string { return helper(build) }`},
		{"join", `import "strings"
func joined(tbl string) string { return strings.Join([]string{"SELECT 1 FROM tenant_", tbl}, "") }`},
		{"unknown_slice", `import "strings"
func opaque(parts []string) string { return strings.Join(parts, " AND ") }`},
		{"format", `import "fmt"
func formatted(tbl string) string { return fmt.Sprintf("SELECT 1 FROM %[1]s_members", tbl) }`},
		{"using", `func using(tbl string) string { return "DELETE FROM users USING " + tbl }`},
		{"table", `func table(tbl string) string { return "TABLE " + tbl }`},
		{"global", `var suffix string
var bad = Value{text: "SELECT 1 FROM tenant_" + suffix}`},
		{"closure", `var Build = func(tbl string) string { return "SELECT 1 FROM tenant_" + tbl }`},
		{"capture", `func capture(tbl string) string { s := "SELECT 1 FROM tenant_"; func() { s += tbl }(); return s }`},
		{"helper_field", `func (v Value) sql() string { return v.text }
func makeSQL(tbl string) string { v := Value{text: "SELECT 1 FROM tenant_" + tbl}; return v.sql() }
func FromHelper(tbl string) string { return makeSQL(tbl) }`},
	}
	for _, tc := range cases {
		writePackageFixture(t, root, "internal/data/authzsql/"+tc.name+".go", "package authzsql\n"+tc.source+"\n")
	}
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, archmap.SQLInventory{})
	if err == nil {
		t.Fatal("accepted unresolved authzsql templates")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for line := range strings.SplitSeq(err.Error(), "\n") {
				if strings.Contains(line, "/"+tc.name+".go:") && strings.Contains(line, "dynamic SQL relation cannot be ruled out") {
					return
				}
			}
			t.Fatalf("missing dynamic relation diagnostic for %s.go in %v", tc.name, err)
		})
	}
}
