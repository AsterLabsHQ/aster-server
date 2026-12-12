package archguard

import (
	"slices"
	"strings"
	"testing"
)

func TestTransactionDebt(t *testing.T) {
	root := t.TempDir()
	const module = "example.org/fixture"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	const domain = "internal/domain/planning"
	const query = "internal/app/query/metrics"
	const platform = "internal/platform/db"
	const methods = `package fixture
import ("context"; "database/sql")
func run(ctx context.Context, db *sql.DB) error {
	tx,err := db.BeginTx(ctx, nil)
	if err != nil {return err}
	defer tx.Rollback()
	return (*sql.Tx).Commit(tx)
}
`
	var managed []ManagedPackage
	for _, dir := range []string{domain, query, platform} {
		policy, ok := classifyPackage(dir)
		if !ok {
			t.Fatal(dir)
		}
		managed = append(managed, ManagedPackage{ImportPath: module + "/" + dir, SQLMode: policy.sql, Owner: policy.owner})
	}
	writePackageFixture(t, root, domain+"/tx.go", methods)
	writePackageFixture(t, root, platform+"/tx.go", methods+`
type End interface {Rollback() error}
func configure(tx *sql.Tx) { tx.Exec("SET LOCAL jit=off") }
`)
	writePackageFixture(t, root, query+"/tx.go", `package fixture
import "database/sql"
func tune(tx *sql.Tx) {
	tx.Exec("SET LOCAL jit=off")
	tx.QueryRow("SELECT set_config('jit','off',true),set_config('work_mem',$1,true)", "8MB")
}
`)
	sites, err := scanSQLPackages(t.Context(), root, managed, writeRegistry{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		query + "/tx.go tune metrics transaction:Exec:SET_LOCAL",
		query + "/tx.go tune metrics transaction:QueryRow:set_config+set_config",
		domain + "/tx.go run planning transaction:BeginTx",
		domain + "/tx.go run planning transaction:Commit",
		domain + "/tx.go run planning transaction:Rollback",
	}
	if !slices.Equal(sites, want) {
		t.Fatalf("transaction debt = %v, want %v", sites, want)
	}
	const invalid = domain + "/invalid.go"
	writePackageFixture(t, root, invalid, `package fixture
import ("context"; "database/sql"; "database/sql/driver")
type End interface {Rollback(context.Context) error}
type EndAlias = driver.Tx
func generic[T, U interface{Commit() error}]() {}
func external[T, U driver.Tx]() {}
func closed(tx *sql.Tx) { finish:=tx.Commit; _=finish() }
`)
	_, err = scanSQLPackages(t.Context(), root, managed, writeRegistry{})
	diagnostics := []string{
		invalid + ":3: transaction interface Rollback outside platform/db",
		invalid + ":4: transaction interface Commit outside platform/db",
		invalid + ":5: transaction interface Commit outside platform/db",
		invalid + ":6: transaction interface Commit outside platform/db",
		invalid + ":7: opaque transaction method value Commit outside platform/db",
	}
	if err == nil || !slices.Equal(strings.Split(err.Error(), "\n"), diagnostics) {
		t.Fatalf("expected one diagnostic per transaction violation at %v, got %v", diagnostics, err)
	}
}
