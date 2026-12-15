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
 type Worker struct{DB *sql.DB}
 func (w Worker) Lookup(id int){w.DB.Query("SELECT * FROM jobs WHERE id=$1",id)}
 `)
	writePackageFixture(t, root, "cmd/project/main.go", `package main
 import "example.com/app/internal/data/store"
 type lookup interface{Lookup()}
 func serve(l lookup, cb func()) {l.Lookup();cb()}
 var unused interface{Lookup(int)}
 func main(){unused=store.Worker{};s:=store.Store{};serve(s,s.Cleanup)}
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
	sites := make(sqlSites)
	managed := []ManagedPackage{{ImportPath: module + "/internal/data/store", SQLMode: SQLOwned, Owner: "store"}}
	if _, err := scanServiceSQL(root, module, managed, loaded, inventory, sites.record); err != nil {
		t.Fatal(err)
	}
	bounds := serviceBoundaries{
		DBExceptionTasks: map[string]archmap.ExceptionTasks{
			"project": {Writes: map[string]string{"identity": "T1"}, Locks: map[string]string{"identity": "T2"}},
		},
		Services: map[string]serviceEntry{"project": {Status: "deployed", Entry: "cmd/project"}},
	}
	var b archmap.GrantReports
	if err := bounds.writeGrants(module, loaded, inventory, map[string]string{"members": "identity", "jobs": archmap.PerServiceInfra}, sites, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.SQL.String(), "'members', 'identity', 'sdl'") || strings.Contains(b.SQL.String(), "'jobs'") {
		t.Fatalf("unexpected grants:\n%s", b.SQL.String())
	}
}
