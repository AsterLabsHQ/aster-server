package archguard

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Exercise the real current import and SQL scanners, then build the projected
// keys with the target roles. V0 does not register any of these target paths.
func TestTargetDebtRenames(t *testing.T) {
	const (
		module      = "example.com/move"
		oldApp      = "internal/domain/workitem"
		app         = "internal/modules/workitem/app"
		oldContract = "internal/contracts/workitemcontract"
		contract    = "internal/modules/workitem/contract"
		oldPort     = "internal/contracts/viewscontract"
		port        = "internal/modules/views/contract"
	)
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	writePackageFixture(t, root, oldApp+"/read.go", `package workitem
import "database/sql"
type Server struct{}
func (s *Server) Read(tx *sql.Tx) { tx.QueryRow("SELECT 1") }
`)
	writePackageFixture(t, root, oldContract+"/port.go", "package workitemcontract\nimport _ \""+module+"/"+oldPort+"\"\n")
	current, ok := classifyPackage(oldApp)
	if !ok || current.sql != SQLOwned {
		t.Fatalf("invalid source policy: %+v", current)
	}
	sites, err := scanSQLPackages(t.Context(), root, []ManagedPackage{{
		ImportPath: module + "/" + oldApp, SQLMode: current.sql, Owner: current.owner,
	}}, writeRegistry{})
	if err != nil {
		t.Fatal(err)
	}
	imports, err := importDebt(root, module, oldContract, "imports", []string{"port.go"}, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || len(imports) != 1 {
		t.Fatalf("source scan missed debt: %v %v", sites, imports)
	}
	next, ok := classifyTarget(app)
	if !ok || next.role != "app" || next.sql != noExecution || next.owner != current.owner {
		t.Fatalf("invalid target policy: %+v", next)
	}
	for _, p := range []string{contract, port} {
		if c, ok := classifyTarget(p); !ok || c.role != "contract" {
			t.Fatalf("expected target contract %s", p)
		}
	}
	if targetAllows(packagePair{contract, port}, productionImport, nil) {
		t.Fatal("contract dependency must remain debt")
	}
	before := migrationDebt{SQL: sites, Imports: imports}
	after := migrationDebt{
		Renames: map[string]string{oldApp: app, oldContract: contract, oldPort: port},
		SQL:     []string{sqlDebtKey(app+"/read.go", "Server.Read", next.owner, "QueryRow")},
		Imports: []string{"contract-contract imports " + contract + "/port.go " + port},
	}
	if err := after.checkTransition(before); err != nil {
		t.Fatal(err)
	}
	reverse := before
	reverse.Renames = map[string]string{app: oldApp, contract: oldContract, port: oldPort}
	if err := reverse.checkTransition(after); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		name   string
		change func(*migrationDebt)
		want   string
	}{
		{"missing SQL mapping", func(d *migrationDebt) { delete(d.Renames, oldApp) }, "unmatched site"},
		{"missing target mapping", func(d *migrationDebt) { delete(d.Renames, oldPort) }, "unmatched site"},
		{"conflicting destinations", func(d *migrationDebt) { d.Renames[oldContract] = port }, "conflicting migration renames"},
		{"overlapping sources", func(d *migrationDebt) { d.Renames["internal/domain"] = "other" }, "conflicting migration renames"},
		{"owner changed", func(d *migrationDebt) { d.SQL[0] = strings.Replace(d.SQL[0], " workitem ", " views ", 1) }, "unmatched site"},
		{"copied SQL", func(d *migrationDebt) { d.SQL = append(d.SQL, d.SQL[0]) }, "unmatched site"},
		{"copied import", func(d *migrationDebt) { d.Imports = append(d.Imports, d.Imports[0]) }, "unmatched site"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			d := migrationDebt{SQL: slices.Clone(after.SQL), Imports: slices.Clone(after.Imports), Renames: maps.Clone(after.Renames)}
			bad.change(&d)
			if err := d.checkTransition(before); err == nil || !strings.Contains(err.Error(), bad.want) {
				t.Fatalf("want %s, got %v", bad.want, err)
			}
		})
	}
}
