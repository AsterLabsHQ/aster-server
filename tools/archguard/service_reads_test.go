package archguard

import (
	"go/ast"
	"path/filepath"
	"reflect"
	"slices"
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

func TestAuthzPredicatePrivileges(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/authzsql/predicate.go", `package authzsql
func Locked() string { return "EXISTS (SELECT 1 FROM members m JOIN users u ON true FOR KEY SHARE OF m)" }
func Sequence() string { return "pg_catalog.curr" + "val('ids') > lastval()" }
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	inventory := archmap.SQLInventory{Tables: []archmap.SQLTable{
		{Name: "members", Owner: "identity"}, {Name: "users", Owner: "identity"},
	}}
	var calls, locks []string
	_, err = scanServiceSQL(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory, func(_ ast.Node, effects archmap.RuntimeSQL) {
		calls = append(calls, effects.Routines...)
		locks = append(locks, effects.Locks...)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(calls, "currval") || !slices.Contains(calls, "lastval") || !slices.Equal(slices.Compact(locks), []string{"members"}) {
		t.Fatalf("authzsql calls %v, locks %v", calls, locks)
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
	// Check real operands (including ActionPolicy's JSON key), materialized
	// CTEs and lateral function calls against the full production schema.
	inventory, err := archmap.InspectServiceSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"entity_types", "project_config_revisions", "field_defs"} {
		if !reads[authzSQLImport][name] {
			t.Errorf("missing %s in %v", name, reads)
		}
	}
}

func TestAuthzStaticTemplates(t *testing.T) {
	root := t.TempDir()
	const module = "github.com/AsterLabsHQ/aster-server"
	writePackageFixture(t, root, "go.mod", "module "+module+`

go 1.26

require github.com/go-kratos/kratos/v3 v3.0.0
replace github.com/go-kratos/kratos/v3 => ./kratos
`)
	writePackageFixture(t, root, "kratos/go.mod", "module github.com/go-kratos/kratos/v3\n\ngo 1.26\n")
	writePackageFixture(t, root, "kratos/log/log.go", `package log
import "context"
func WarnContext(ctx context.Context, msg string, args ...any) {}
`)
	writePackageFixture(t, root, "internal/data/authzsql/predicate.go", `package authzsql
import (
	"context"
	errs "errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	klog "github.com/go-kratos/kratos/v3/log"
)
func RowVisible(a string) string {
	return strings.Join([]string{a, "EXISTS (SELECT 1 FROM records)"}, " AND ")
}
func audience(predicate string) string {
	var s string
	s = "EXISTS (SELECT 1 FROM visible_accounts v JOIN LATERAL account_scope(v.id) acl ON true)"
	s += " AND " + predicate
	return s
}
func joined() string {
	return strings.Join([]string{"SELECT 1 FR", "OM tenant_", "members"}, "")
}
func separator() string { return strings.Join([]string{"SELECT 1", "projects"}, " FROM ") }
func formatted() string { return fmt.Sprintf("SELECT 1 FROM %[1]s", "accounts") }
func fromHelper() string { return prefix() + "OM grants" }
func local() string {
	s := "SELECT 1 FR"
	s += "OM user_roles"
	return s
}
func named() (s string) {
	s = "SELECT 1 "
	s += "FR"
	s += "OM team_members"
	return
}
type Value struct { text string }
func (v Value) sql() string { return v.text }
func distinct(v Value) string {
	return "r.project_id IS NOT DISTINCT FROM " + v.sql() + " AND r.id IS DISTINCT FROM " + v.sql()
}
func trim(v Value) string {
	return "TRIM(BOTH " + v.sql() + " FROM r.title) <> ''"
}
func staticTable(v Value) string {
	const tbl = "static_table"
	return "r.id = " + v.sql() + " AND EXISTS (SELECT 1 FROM " + tbl + ")"
}
func combined(a, b string) string { return "(" + a + " AND " + b + ")" }
func grouped(a, b string) string { return "(" + a + ") AND (" + b + ")" }
func double(a string) string { return "((" + a + ")) AND b" }
func negated(a string) string { return "NOT (" + a + ") AND b" }
func single(a string) string { return "(" + a + ")" }
func converted(s string) string {
	type predicate string
	return "TRUE AND " + string(predicate(s))
}
func alias(v Value) string {
	return "SELECT 1 FROM entity_types vt WHERE vt.id = " + v.sql() + " AND EXISTS (SELECT 1 FROM vt)"
}
func nested(v Value) string {
	type fragment string
	return strings.Join([]string{"TRIM(BOTH ", v.sql(), string(fragment(" FROM r.title)"))}, "") +
		fmt.Sprintf(" IN (SELECT %[1]s FROM %[2]s WHERE %[1]s IS NOT NULL)", "title", "titles")
}
func wrapped(v Value) string {
	return "TRIM(BOTH " + v.sql() + string((fmt.Sprintf(" FROM %s)", "r.title")))
}
func accept(s string) {}
func predicates(k string, i int) string {
	checks := map[string]string{"link": fmt.Sprintf("EXISTS (SELECT 1 FROM %s)", "record_links")}
	parts := []string{strings.Join([]string{"EXISTS (SELECT 1", "notes)"}, " FROM ")}
	accept(fmt.Sprintf("SELECT 1 FROM %s", "arguments"))
	_ = struct{ predicate string }{predicate: fmt.Sprintf("SELECT 1 FROM %s", "struct_fields")}
	name := "before_write"
	name, _ = "after_write", []string{fmt.Sprintf("SELECT 1 FROM %s", name)}
	return "TRUE AND " + checks[k] + " OR " + parts[i]
}
func receiver() string {
	v := Value{text: "receiver_table"}
	return "SELECT 1 FROM " + v.sql()
}
func methodExpression() string {
	v := Value{text: "SELECT 1 FR"}
	return Value.sql(v) + "OM method_table"
}
func captured() {
	prefix := "SELECT 1 FROM "
	_ = func() { _ = prefix + "captured_table" }
}
func visible() string { return "SELECT 1 FROM active AS a WHERE EXISTS (SELECT 1 FROM a)" }
func forward() string { return "SELECT 1 FROM by_name JOIN by_format ON true JOIN by_join ON true" }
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
func report(ctx context.Context, logger *slog.Logger) error {
	const msg = "authzsql: missing table alias"
	slog.Error(msg)
	logger.InfoContext(ctx, msg)
	(*slog.Logger).Warn(logger, msg)
	slog.Log(ctx, slog.LevelInfo, msg, "query", fmt.Sprintf("SELECT 1 FROM %s", "log_attrs"))
	klog.WarnContext(ctx, msg, "query", "SELECT 1 FROM kratos_attrs")
	return errs.New(msg)
}
func branchDiagnostic(b bool) error {
	var msg string
	if b { msg = "authzsql: missing table alias" } else { msg = "authzsql: missing table name" }
	msg += " in table context"
	if b { msg := "SELECT 1 FROM shadow_query"; accept(msg) }
	return errs.New(msg)
}
func cyclicDiagnostic() error {
	msg := "authzsql: missing"
	msg = msg + " table alias"
	msg = fmt.Sprintf("%s in table context", msg)
	copy := msg
	msg = copy + " table reference"
	return errs.New(msg)
}
func loggedReturn() (s string) {
	s = "SELECT 1 FROM logged_return"
	log.Print(s)
	return
}
func explicitReturn() (s string) {
	s = "authzsql: missing table alias"
	log.Print(s)
	_ = func() (s string) {
		s = "SELECT 1 FROM logged_closure"
		log.Print(s)
		return
	}
	return "true"
}
`)
	writePackageFixture(t, root, "internal/data/authzsql/zhelper.go", `package authzsql
import ("fmt"; "strings")
const activeSQL = "WITH active AS MATERIALIZED (SELECT id FROM records) SELECT id FROM active"
const cte = "by_name"
const prefixSQL = "WITH " + cte
const nameSQL = prefixSQL + " AS (SELECT id FROM source_name) SELECT id FROM " + cte
func formatCTE() string {
	return fmt.Sprintf("WITH %[1]s AS (SELECT id FROM source_format) SELECT id FROM %[1]s", "by_format")
}
func joinCTE() string {
	return strings.Join([]string{"WITH", "by_join", "AS (SELECT id FROM source_join) SELECT id FROM", "by_join"}, " ")
}
func prefix() string { return "SELECT 1 FR" }
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"records": true, "tenant_members": true, "projects": true, "accounts": true,
		"grants": true, "user_roles": true, "team_members": true, "fallback_table": true,
		"branches": true, "field_sources": true, "receiver_table": true, "method_table": true,
		"account_rows": true, "captured_table": true,
		"record_links": true, "notes": true, "arguments": true, "struct_fields": true,
		"before_write": true, "log_attrs": true, "kratos_attrs": true,
		"static_table": true, "entity_types": true, "titles": true, "shadow_query": true,
		"logged_return": true, "logged_closure": true,
		"source_name": true, "source_format": true, "source_join": true,
	}
	inventory := archmap.SQLInventory{
		Views:     []archmap.SQLView{{Name: "visible_accounts", Reads: []string{"account_rows"}}},
		Functions: []archmap.SQLFunction{{Name: "account_scope"}},
	}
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

func TestAuthzUnknownRelations(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/authzsql/predicate.go", `package authzsql
import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
)
func mixedJoin() string {
	return strings.Join([]string{"SELECT 1 FROM missing_join_prefix", 2: "true"}, " JOIN missing_join_separator ")
}
func check(k string) string {
	checks := map[string]string{"link": fmt.Sprintf("EXISTS (SELECT 1 FROM %s)", "missing_map")}
	s := "SELECT 1 FROM shared_message"
	_ = errors.New(s)
	slog.Info("diagnostic", "query", "SELECT 1 FROM missing_attr")
	_ = slog.String("query", "SELECT 1 FROM missing_value")
	return s + " WHERE " + checks[k]
}
type Value struct{ text string }
func (v Value) sql() string { return v.text }
func method() string {
	v := Value{text: "EXISTS (SELECT 1 FROM record_"}
	return v.sql() + "links)"
}
func trim(v Value) string {
	return "TRIM(BOTH " + v.sql() + " FROM (SELECT title FROM missing_trim)) <> ''"
}
func staticTable(v Value) string {
	const tbl = "missing_static"
	return "r.id = " + v.sql() + " AND EXISTS (SELECT 1 FROM " + tbl + ")"
}
func combined(a, b string) string {
	return "(" + a + " AND " + b + " AND EXISTS (SELECT 1 FROM missing_group))"
}
func alias(v Value) string {
	return "SELECT 1 FROM record_links vt WHERE vt.id = " + v.sql() + " AND EXISTS (SELECT 1 FROM missing_alias)"
}
func shared(b bool) string {
	var msg string
	if b { msg = "SELECT 1 FROM shared_branch" }
	msg += " JOIN shared_append ON true"
	_ = errors.New(msg)
	return msg
}
func addressed() {
	msg := "SELECT 1 FROM addressed_message"
	_ = fmt.Errorf("%p", &msg)
	_ = errors.New(msg)
}
func mixedCycle() string {
	msg := "SELECT 1 FROM shared_cycle"
	msg = msg + " JOIN shared_suffix ON true"
	msg = fmt.Sprintf("%s JOIN shared_format ON true", msg)
	_ = errors.New(msg)
	return msg
}
func unknownCTE() string {
	const name = "local_cte"
	return "WITH " + name + " AS (SELECT id FROM missing_cte) SELECT id FROM " + name + " JOIN missing_outer ON true"
}
func unknownFormat() string {
	return fmt.Sprintf("WITH %[1]s AS (SELECT id FROM missing_format) SELECT id FROM %[1]s", "format_rows")
}
func unknownJoin() string {
	return strings.Join([]string{"WITH", "join_rows", "AS (SELECT id FROM missing_join) SELECT id FROM join_rows"}, " ")
}
func unused() { _ = []string{"SELECT 1 FROM public.missing_table"} }
func assembled() string { return "SELECT 1 FR" + "OM missing_source" }
const scoped = "SELECT 1 FROM record_links AS local_name"
const outside = "SELECT 1 FROM local_name"
const self = "SELECT 1 FROM missing_self AS missing_self"
const unknownCall = "SELECT * FROM missing_function()"
const writes = "UPDATE missing_target SET id = 1"
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	// Even if the completed method call names a real table, the Value
	// initializer is a separate template and must be checked on its own.
	inventory := archmap.SQLInventory{Tables: []archmap.SQLTable{{Name: "record_links", Owner: "workitem"}}}
	_, err = serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory)
	if err == nil {
		t.Fatal("accepted unknown authzsql relations")
	}
	for _, name := range []string{
		"record_", "public.missing_table", "missing_source", "local_name", "missing_self", "missing_function", "missing_target",
		"missing_map", "shared_message", "missing_attr", "missing_value",
		"missing_join_prefix", "missing_join_separator",
		"missing_trim", "missing_static", "missing_group", "missing_alias",
		"shared_branch", "shared_append", "addressed_message",
		"shared_cycle", "shared_suffix", "shared_format",
		"missing_cte", "missing_outer", "missing_format", "missing_join",
	} {
		t.Run(name, func(t *testing.T) {
			for line := range strings.SplitSeq(err.Error(), "\n") {
				if strings.Contains(line, `unknown relation "`+name+`"`) {
					return
				}
			}
			t.Fatalf("missing unknown relation diagnostic for %s in %v", name, err)
		})
	}
}

func TestAuthzUnresolvedTemplates(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	// Load the package once, but require a separate diagnostic for every source.
	cases := []struct{ name, source string }{
		{"buffer", `import "bytes"
func buffer(buf *bytes.Buffer) string { return "TRUE AND " + string(buf.Bytes()) }`},
		{"bytes", `func bytesPredicate(b []byte) string { return "(" + string(b) + ")" }`},
		{"runes", `func runesPredicate(b []rune) string { return "SELECT 1 FROM " + string(b) }`},
		{"grouped", `func grouped(a, b string) string { return "(" + a + ") AND EXISTS (SELECT 1 FROM " + b + ")" }`},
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
		{"keyed_join", `import "strings"
func keyedJoin() string { return strings.Join([]string{1: "1", 0: "SELECT "}, "") }`},
		{"spread_format", `import "fmt"
func spreadFormat(args []any) string { return fmt.Sprintf("id = %s", args...) }`},
		{"format", `import "fmt"
func formatted(tbl string) string { return fmt.Sprintf("SELECT 1 FROM %[1]s_members", tbl) }`},
		{"extra_arg", `import "fmt"
func extraArg() string { return fmt.Sprintf("id = %s", "1", "unused") }`},
		{"unused_index", `import "fmt"
func unusedIndex() string { return fmt.Sprintf("id = %[2]s", "unused", "1") }`},
		{"using", `func using(tbl string) string { return "DELETE FROM users USING " + tbl }`},
		{"table", `func table(tbl string) string { return "TABLE " + tbl }`},
		{"update", `func update(tbl string) string { return "UPDATE " + tbl + " SET id = 1" }`},
		{"into", `func into(tbl string) string { return "INSERT INTO " + tbl + " VALUES (1)" }`},
		{"schema", `func qualified(tbl string) string { return "public." + tbl }`},
		{"suffix", `func suffixOf(tbl string) string { return "WHERE id = " + tbl + "_id" }`},
		{"prefix", `func prefixOf(tbl string) string { return "WHERE id = record_" + tbl }`},
		{"discarded", `func discarded(tbl string) { _ = []string{"SELECT 1 FROM " + tbl} }`},
		{"map_format", `import "fmt"
func mapFormat(tbl, k string) string {
	checks := map[string]string{"link": fmt.Sprintf("EXISTS (SELECT 1 FROM %s)", tbl)}
	return "TRUE AND " + checks[k]
}`},
		{"slice_join", `import "strings"
func sliceJoin(tbl string) { _ = []string{strings.Join([]string{"SELECT 1", tbl}, " FROM ")} }`},
		{"argument", `import "fmt"
func argument(tbl string, use func(string)) { use(fmt.Sprintf("SELECT 1 FROM %s", tbl)) }`},
		{"map_index", `func mapIndex(tables map[string]string, key string) string { return "SELECT 1 FROM " + tables[key] }`},
		{"slice_index", `func sliceIndex(tables []string, i int) string { return "SELECT 1 FROM x." + tables[i] }`},
		{"only", `func only(tbl string) { _ = "SELECT 1 FROM ONLY " + tbl }`},
		{"list", `func list(tbl string) { _ = "SELECT 1 FROM records, " + tbl }`},
		{"unsupported", `import "fmt"
func unsupported(tbl string) { _ = fmt.Sprintf("SELECT 1 FROM %q", tbl) }`},
		{"indirect", `func indirect() string {
	s := "records"
	p := &s
	change := func() { *p = "members" }
	s = "records"
	change()
	return "SELECT 1 FROM " + s
}`},
		{"overwritten", `import "fmt"
func overwritten(tbl string) { var s string; s = fmt.Sprintf("FROM %s", tbl); s = ""; _ = len(s) }`},
		{"initializer", `import "fmt"
func initializer(tbl string) { var s = fmt.Sprintf("JOIN %s", tbl); s = ""; _ = len(s) }`},
		{"package_initializer", `import "fmt"
var relation string
var discardedQuery = fmt.Sprintf("FROM %s", relation)`},
		{"append_rhs", `import "fmt"
func appendRHS(tbl string) { s := ""; s += fmt.Sprintf("JOIN %s", tbl); _ = len(s) }`},
		{"private_return", `import "fmt"
func derive(tbl string) string { return fmt.Sprintf("SELECT 1 FROM %s", tbl) }
func invoke() { derive("records") }`},
		{"receiver", `func dynamicReceiver(v Value) string { return "SELECT 1 FROM " + v.sql() }`},
		{"global", `var suffix string
var bad = Value{text: "SELECT 1 FROM tenant_" + suffix}`},
		{"closure", `var Build = func(tbl string) string { return "SELECT 1 FROM tenant_" + tbl }`},
		{"read_capture", `func readCapture() {
	prefix := "SELECT 1 FROM "
	_ = func(tbl string) { _ = prefix + tbl }
}`},
		{"later_write", `func laterWrite() {
	prefix := "WHERE "
	add := func(tbl string) { _ = prefix + tbl }
	prefix = "SELECT 1 FROM "
	add("records")
}`},
		{"capture", `func capture(tbl string) string { s := "SELECT 1 FROM tenant_"; func() { s += tbl }(); return s }`},
		{"closure_append", `func rewrite(audience string) string {
	var s string
	add := func(tbl string) { s += " AND EXISTS (SELECT 1 FROM " + tbl + ")" }
	s = audience
	add("records")
	return s
}`},
		{"before_closure", `func before() string {
	s := "records"
	q := "SELECT 1 FROM " + s
	_ = func() { s = "members" }
	return q
}`},
		{"after_closure", `func after() string {
	var s string
	change := func() { s = "members" }
	s = "records"
	change()
	return "SELECT 1 FROM " + s
}`},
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
