package archguard

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// Exercise the actual query functions before the deployed workloads bind them.
// As in a service main, the only roots are Observe and the supplied reader.
func TestBacklogServiceSQLReachability(t *testing.T) {
	const root = "../.."
	const module = "github.com/AsterLabsHQ/aster-server"
	const path = module + "/internal/data/query/backlog/queues"
	loaded, err := loadTypedPackages(t.Context(), root, []string{path}, serviceTarget)
	if err != nil {
		t.Fatal(err)
	}
	// Only queues has SSA bodies here. Keep other services' repositories
	// out of its imports even when no SQL from them is visible to this scan.
	for dep := range loaded[0].Imports {
		if strings.HasPrefix(dep, module+"/internal/data/") && dep != module+"/internal/data/db" {
			t.Errorf("shared backlog readers import %s", dep)
		}
	}
	inventory, err := archmap.InspectServiceSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	bounds, err := readServiceBoundaries(root)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := bounds.tableServices(inventory.Tables)
	if err != nil {
		t.Fatal(err)
	}
	sites := make(sqlSites)
	managed := []ManagedPackage{{ImportPath: path, SQLMode: SQLReadOnly}}
	if _, err := scanServiceSQL(root, module, managed, loaded, inventory, sites.record); err != nil {
		t.Fatal(err)
	}
	prog, built := ssautil.Packages(loaded, ssa.BuildSerially|ssa.InstantiateGenerics)
	prog.Build()
	pkg := built[0]
	positions := slices.Sorted(maps.Keys(sites))
	for _, reader := range []string{"Project", "WorkItem", "Planning", "Asset", "Notification", "OpenPlatform"} {
		direct := sites.reachable(pkg, positions, pkg.Func("Observe"), pkg.Func(reader))
		effects, err := archmap.ExpandRuntimeSQL(inventory, direct)
		if err != nil {
			t.Fatal(err)
		}
		var own bool
		for _, name := range effects.Reads {
			switch owner := owners[name]; owner {
			case strings.ToLower(reader):
				own = true
			case archmap.PerServiceInfra, "":
			default:
				t.Errorf("%s can read %s.%s", reader, owner, name)
			}
		}
		if !own {
			t.Errorf("%s reaches no service tables: %v", reader, effects.Reads)
		}
	}
}

func TestServiceGrantsRejectTableDDL(t *testing.T) {
	// Independently of drift, even a matching generated file must fail.
	sql := []byte("CREATE VIEW grants AS VALUES (1); AlTeR /* test */ TABLE t ADD extra text;")
	if err := archmap.CheckServiceGrants(sql, sql); err == nil || !strings.Contains(err.Error(), "table DDL") {
		t.Fatalf("expected table DDL rejection, got %v", err)
	}
}

func TestServiceGrantsFollowSuppliedPorts(t *testing.T) {
	root := t.TempDir()
	const module = "example.com/app"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/store/store.go", `package store
 import "database/sql"
 type Store struct{ DB *sql.DB }
 func (s Store) Lookup(){s.DB.Query("SELECT * FROM agent_limits FOR SHARE")}
 func (s Store) Cleanup(){s.DB.Exec("DELETE FROM agent_limits")}
 func (s Store) Job(){s.DB.Exec("UPDATE jobs SET active = true")}
 func (s Store) Bound(){s.DB.Exec("DELETE FROM callbacks")}
 func (s Store) Factory(){_=func(){s.DB.Exec("DELETE FROM closures")}}
 type Duplicate struct{ DB *sql.DB }
 func (s Duplicate) Lookup(){s.DB.Exec("DELETE FROM duplicates")}
 type Worker struct{DB *sql.DB}
 func (w Worker) Lookup(id int){w.DB.Query("SELECT * FROM jobs WHERE id=$1",id)}
 `)
	writePackageFixture(t, root, "cmd/project/main.go", `package main
 import "example.com/app/internal/data/store"
 type lookup interface{Lookup()}
 func serve(l lookup, cb func()) {l.Lookup();cb()}
 var unused interface{Lookup(int)}
 type other interface{Lookup()}
 var same other
 var bound func()
 func main(){unused=store.Worker{};s:=store.Store{};serve(s,s.Cleanup)
 same=store.Duplicate{};bound=s.Bound;s.Factory()}
 `)
	_, listed, err := listPackagesFor(t.Context(), root, serviceTarget)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadProduction(t.Context(), root, listed)
	if err != nil {
		t.Fatal(err)
	}
	// Lock grants require a real migrated column even for the synthetic binary.
	inventory, err := archmap.InspectServiceSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	inventory.Tables = []archmap.SQLTable{{Name: "agent_limits", Owner: "store"}, {Name: "jobs", Owner: "store"}}
	owners := map[string]string{"agent_limits": "identity", "jobs": archmap.PerServiceInfra}
	// These three sites conservatively count even without a runtime call.
	for _, name := range []string{"callbacks", "duplicates", "closures"} {
		inventory.Tables = append(inventory.Tables, archmap.SQLTable{Name: name, Owner: "store"})
		owners[name] = "identity"
	}
	sites := make(sqlSites)
	managed := []ManagedPackage{{ImportPath: module + "/internal/data/store", SQLMode: SQLOwned, Owner: "store"}}
	if _, err := scanServiceSQL(root, module, managed, loaded, inventory, sites.record); err != nil {
		t.Fatal(err)
	}
	bounds := serviceBoundaries{
		DBLockColumns: map[string]string{"agent_limits": "runtime_lock"},
		DBExceptionTasks: map[string]archmap.ExceptionTasks{
			"project": {Writes: map[string]string{"identity": "T1"}, Locks: map[string]string{"identity": "T2"}},
		},
		Services: map[string]serviceEntry{"project": {Status: "deployed", Entry: "cmd/project"}},
	}
	var b archmap.GrantReports
	if err := bounds.writeGrants(module, loaded, inventory, owners, sites, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.SQL.String(), "'agent_limits', 'identity', 'sdl'") || strings.Contains(b.SQL.String(), "'jobs'") {
		t.Fatalf("unexpected grants:\n%s", b.SQL.String())
	}

	for table, origin := range map[string]string{"callbacks": "store.Store.Bound", "duplicates": "store.Duplicate.Lookup", "closures": "store.Store.Factory"} {
		found := false
		for line := range strings.Lines(b.Exceptions.String()) {
			if strings.Contains(line, "`"+table+"`") && strings.Contains(line, origin) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing conservative site %s (%s): %s", table, origin, b.Exceptions.String())
		}
	}
}
