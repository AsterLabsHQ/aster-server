package archguard

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestServiceGrantsFollowSuppliedPorts(t *testing.T) {
	root := t.TempDir()
	const module = "example.com/app"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/store/store.go", `package store
 import "database/sql"
 type Store struct{ DB *sql.DB }
 func (s Store) Lookup(){s.DB.Query("SELECT * FROM members FOR SHARE")}
 func (s Store) Cleanup(){s.DB.Exec("DELETE FROM members")}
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
	inventory := archmap.SQLInventory{Tables: []archmap.SQLTable{{Name: "members", Owner: "store"}, {Name: "jobs", Owner: "store"}}}
	owners := map[string]string{"members": "identity", "jobs": archmap.PerServiceInfra}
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
		DBLockColumns: map[string]string{"members": "runtime_lock"},
		DBExceptionTasks: map[string]archmap.ExceptionTasks{
			"project": {Writes: map[string]string{"identity": "T1"}, Locks: map[string]string{"identity": "T2"}},
		},
		Services: map[string]serviceEntry{"project": {Status: "deployed", Entry: "cmd/project"}},
	}
	var b archmap.GrantReports
	if err := bounds.writeGrants(module, loaded, inventory, owners, sites, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.SQL.String(), "'members', 'identity', 'sdl'") || strings.Contains(b.SQL.String(), "'jobs'") {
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
