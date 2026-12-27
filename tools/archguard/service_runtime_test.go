package archguard

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// The deployed Workloads are still empty. Exercise each reader with the shared
// snapshot, including SQL reached through its transitive in-module dependencies.
func TestBacklogServiceSQLReachability(t *testing.T) {
	const root = "../.."
	const module = "github.com/AsterLabsHQ/aster-server"
	const onesBacklog = module + "/internal/data/query/backlog"
	const path = onesBacklog + "/queues"
	bounds, err := readServiceBoundaries(root)
	if err != nil {
		t.Fatal(err)
	}
	listed := backlogDependencies(t, root, module, onesBacklog, path, bounds)
	managed, err := checkPackageDependencies(module, listed)
	if err != nil {
		t.Fatal(err)
	}
	imports := make([]string, 0, len(managed))
	for _, unit := range managed {
		imports = append(imports, unit.ImportPath)
	}
	loaded, err := loadTypedPackages(t.Context(), root, imports, append(slices.Clone(serviceTarget), "GOFLAGS=-p=1"))
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := archmap.InspectServiceSQLInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := bounds.tableServices(inventory.Tables)
	if err != nil {
		t.Fatal(err)
	}
	sites := make(sqlSites)
	if _, err := scanServiceSQL(root, module, managed, loaded, inventory, sites.record); err != nil {
		t.Fatal(err)
	}
	prog, _ := ssautil.Packages(loaded, ssa.BuildSerially|ssa.InstantiateGenerics)
	prog.Build()
	pkg := prog.ImportedPackage(path)
	if pkg == nil || pkg.Func("Observe") == nil {
		t.Fatal("missing queues.Observe")
	}
	positions := slices.Sorted(maps.Keys(sites))
	for reader, want := range map[string][]string{
		"Project":      {"background_job_leases", "invitation_role_jobs", "project_workflow_upgrade_jobs", "work_item_type_reuses"},
		"WorkItem":     {"background_job_leases", "cross_space_sync_jobs", "record_batches", "record_exports", "record_import_sessions", "record_node_intents"},
		"Planning":     {"background_job_leases", "cross_project_node_start_jobs"},
		"Asset":        {"background_job_leases", "file_uploads"},
		"Notification": {"job_delivery_scopes", "notification_channel_deliveries"},
		"OpenPlatform": {"event_webhook_deliveries", "job_delivery_scopes"},
	} {
		if pkg.Func(reader) == nil {
			t.Fatalf("missing queues.%s", reader)
		}
		direct := sites.reachable(pkg, positions, pkg.Func("Observe"), pkg.Func(reader))
		effects, err := archmap.ExpandRuntimeSQL(inventory, direct)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(effects.Reads, want) || len(effects.Writes) != 0 || len(effects.Locks) != 0 {
			t.Errorf("%s reads %v, writes %v, locks %v; want only reads %v", reader, effects.Reads, effects.Writes, effects.Locks, want)
		}
		for _, name := range effects.Reads {
			if owner := owners[name]; owner != strings.ToLower(reader) && owner != archmap.PerServiceInfra {
				t.Errorf("%s can read %s.%s", reader, owner, name)
			}
		}
	}
}

func backlogDependencies(t *testing.T, root, module, onesBacklog, path string, bounds serviceBoundaries) []listedPackage {
	t.Helper()
	roots := []string{path}
	for _, service := range bounds.Services {
		if service.Status == "deployed" {
			roots = append(roots, module+"/"+service.Entry)
		}
	}
	// Get only the import graph for the binaries. Request syntax and build SSA
	// separately for the local reader closure, leaving external packages opaque.
	graph, err := packages.Load(&packages.Config{
		Context: t.Context(), Dir: root, Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps,
		BuildFlags: []string{"-mod=readonly"},
		Env:        append(append(os.Environ(), "GOWORK=off", "GOPACKAGESDRIVER=off"), serviceTarget...),
	}, roots...)
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(graph) != 0 || len(graph) != len(roots) {
		t.Fatal("incomplete production backlog import graph")
	}
	var listed []listedPackage
	for _, entry := range graph {
		packages.Visit([]*packages.Package{entry}, func(p *packages.Package) bool {
			if !strings.HasPrefix(p.PkgPath, module+"/") {
				return false
			}
			if entry.PkgPath == path {
				listed = append(listed, listedPackage{ImportPath: p.PkgPath, Imports: slices.Sorted(maps.Keys(p.Imports))})
			} else if p.PkgPath == onesBacklog {
				// Automation spans multiple services and is restricted to ones.
				t.Errorf("%s imports backlog.Automation from ones", entry.PkgPath)
			} else if p.PkgPath == path {
				t.Errorf("%s binds backlog readers; check the real workload binding before handover", entry.PkgPath)
			}
			return true
		}, nil)
	}
	return listed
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
