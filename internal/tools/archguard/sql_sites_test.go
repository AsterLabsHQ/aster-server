package archguard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMigrationSQLCallbackDebt(t *testing.T) {
	root := t.TempDir()
	const module = "example.org/fixture"
	const dir = "internal/domain/definition"
	const path = dir + "/jobs.go"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	managed := []ManagedPackage{{ImportPath: module + "/" + dir, Owner: "definition", SQLMode: SQLOwned}}
	const fixture = `package definition
import "database/sql"
type Service struct{}
func ReadWrite(_ int, f func()) error { f(); return nil }
func pair(a, b func()) { a(); b() }
func (Service) run(tx *sql.Tx) {
	txErr := ReadWrite(0, func() { %s })
	settleErr := ReadWrite(0, func() { %s })
	_, _ = txErr, settleErr
	ReadWrite(0, func() { %s })
	ReadWrite(0, func() { %s })
	pair(func() { tx.QueryRow("SELECT 3") }, func() {
		ReadWrite(0, func() { tx.QueryRow("SELECT 4") })
	})
}
`
	scan := func(first, second, third, fourth string) []string {
		t.Helper()
		writePackageFixture(t, root, path, fmt.Sprintf(fixture, first, second, third, fourth))
		sites, err := scanSQLPackages(t.Context(), root, managed, writeRegistry{})
		if err != nil {
			t.Fatal(err)
		}
		return sites
	}
	const call = `tx.QueryRow("SELECT 1");`
	initial := scan(call, call, call, "")
	key := func(callback string) string {
		return path + " Service.run." + callback + " definition QueryRow"
	}
	want := []string{key("@ReadWrite[2]"), key("@pair[1]"), key("@pair[2].@ReadWrite[2]"), key("settleErr@ReadWrite[2]"), key("txErr@ReadWrite[2]")}
	if !slices.Equal(initial, want) {
		t.Fatalf("callback sites = %q, want %q", initial, want)
	}
	t.Run("pure callback move", func(t *testing.T) {
		// Exercise both physical paths with the same owner. The production
		// classifier still only knows the current directory structure.
		const moved = dir + "/moved"
		source := fmt.Sprintf(fixture, call+call, call, call, call)
		writePackageFixture(t, root, path, source)
		writePackageFixture(t, root, moved+"/jobs.go", source)
		units := append(slices.Clone(managed), ManagedPackage{
			ImportPath: module + "/" + moved, Owner: "definition", SQLMode: SQLOwned,
		})
		sites, err := scanSQLPackages(t.Context(), root, units, writeRegistry{})
		if err != nil {
			t.Fatal(err)
		}
		before := migrationDebt{Renames: map[string]string{moved: dir}}
		after := migrationDebt{Renames: map[string]string{dir: moved}}
		for _, site := range sites {
			if strings.HasPrefix(site, path+" ") {
				before.SQL = append(before.SQL, site)
			} else {
				after.SQL = append(after.SQL, site)
			}
		}
		// Include a repeated key, same-class siblings and a nested callback.
		wantBefore := append(slices.Clone(want), key("txErr@ReadWrite[2]"), key("@ReadWrite[2]#2"))
		slices.Sort(wantBefore)
		if !slices.Equal(before.SQL, wantBefore) {
			t.Fatalf("pre-move callback sites = %q, want %q", before.SQL, wantBefore)
		}
		// Each transition checks a subset. Checking both directions also
		// detects lost occurrences of a repeated key.
		if err := after.checkTransition(before); err != nil {
			t.Fatal(err)
		}
		if err := before.checkTransition(after); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("same callback SQL edit", func(t *testing.T) {
		edited := scan("\n\ntx.QueryRow(\"SELECT 42\")", call, call, "")
		if !slices.Equal(edited, initial) {
			t.Fatalf("SQL text or line change altered callback identities: %q", edited)
		}
	})
	for _, tc := range []struct{ name, first, second, third, fourth, unmatched string }{
		{"move to settlement", "", call + call, call, "", "settleErr@ReadWrite[2]"},
		{"move to empty sibling", call, call, "", call, "@ReadWrite[2]#2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			moved := scan(tc.first, tc.second, tc.third, tc.fourth)
			err := subsetOf(moved, initial)
			if err == nil || !strings.Contains(err.Error(), key(tc.unmatched)) {
				t.Fatalf("want unmatched %s, got %v", tc.unmatched, err)
			}
			t.Log(err)
		})
	}
}

func TestEntrySQLIsSingleUseAndBindsResolvedStatement(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module ones.local/backend\n\ngo 1.25.0\n")
	const statementPath = "internal/kernel/events/crossspace_snapshot.go"
	statement, err := os.ReadFile(filepath.Join("..", "..", "..", statementPath))
	if err != nil {
		t.Fatal(err)
	}
	writePackageFixture(t, root, statementPath, string(statement))

	// Same call, with a renamed qualifier and a line break. The synthetic
	// function only needs to preserve the symbol and callback identities.
	const prefix = `package api
import (
    "context"
    "database/sql"
    renamed "ones.local/backend/internal/kernel/events"
)
func NewCrossSpaceService(ctx context.Context, tx *sql.Tx,tenantID,eventID string, payload []byte) {
    CaptureEventAuthorizations := func() {
`
	const call = `        tx.ExecContext(ctx, renamed.CaptureEventAuthorizationsSQL,
             tenantID, eventID, string(payload))
`
	const suffix = `    }
    CaptureEventAuthorizations()
}
`
	const file = "internal/api/crossspace_composition.go"
	managed := []ManagedPackage{{ImportPath: "ones.local/backend/internal/api", SQLMode: SQLForbidden}}
	check := func(calls string, want ...string) []string {
		t.Helper()
		writePackageFixture(t, root, file, prefix+calls+suffix)
		sites, err := scanSQLPackages(t.Context(), root, managed, writeRegistry{})
		if len(want) == 0 && err != nil {
			t.Fatal(err)
		}
		for _, part := range want {
			if err == nil || !strings.Contains(err.Error(), part) {
				t.Fatalf("expected %q, got %v", part, err)
			}
		}
		return sites
	}
	initial := check(call)
	duplicate := check(call+call, "cannot execute SQL directly")
	if len(initial) != 1 || len(duplicate) != 2 || duplicate[0] != initial[0] || duplicate[1] != initial[0] {
		t.Fatalf("site multiplicity lost: initial %v, duplicate %v", initial, duplicate)
	}
	writePackageFixture(t, root, statementPath, "package events\nconst CaptureEventAuthorizationsSQL = \"SELECT 1\"\n")
	check(call, "cannot execute SQL directly", "unused entry SQL permission")
}

func TestMigrationSQLDebtScope(t *testing.T) {
	root := t.TempDir()
	const module = "example.org/fixture"
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	const domain = "internal/domain/workitem"
	const query = "internal/app/query/metrics"
	const source = "package fixture\nimport \"database/sql\"\n"
	writePackageFixture(t, root, domain+"/store.go", source+`
type Writer struct{}
func (Writer) Update(tx *sql.Tx) {
	tx.Exec("UPDATE records SET title = 'draft'")
	tx.Exec("UPDATE records SET title = 'done' WHERE id = 1")
}
var capture = func(tx *sql.Tx) { tx.QueryRow("SELECT 1") }
`)
	writePackageFixture(t, root, query+"/report.go", source+`
func report(tx *sql.Tx) {
	tx.QueryRow("SELECT 'FOR UPDATE', count(*) FROM records")
	const lock = " FOR /* comment */ KEY SHARE"
	tx.Query("SELECT id FROM records" + lock)
}
`)
	var units []ManagedPackage
	for _, dir := range []string{domain, query, "internal/kernel/authzread", "internal/kernel/events", "internal/platform/db", "internal/tools/bench", testSupportPath} {
		if dir != domain && dir != query {
			writePackageFixture(t, root, dir+"/read.go", source+`func read(db *sql.DB) { db.QueryRow("SELECT 1") }`)
		}
		policy, ok := classifyPackage(dir)
		if !ok {
			t.Fatalf("unclassified fixture %s", dir)
		}
		units = append(units, ManagedPackage{ImportPath: module + "/" + dir, SQLMode: policy.sql, Owner: policy.owner})
	}
	sites, err := scanSQLPackages(t.Context(), root, units, writeRegistry{owners: map[string]string{"records": "workitem"}})
	if err != nil {
		t.Fatal(err)
	}
	const key = domain + "/store.go Writer.Update workitem Exec"
	if len(sites) != 4 || !strings.HasPrefix(sites[0], query+"/report.go report metrics Query ") ||
		!slices.Equal(sites[1:], []string{domain + "/store.go <package>.capture workitem QueryRow", key, key}) {
		t.Fatalf("unexpected debt: %v", sites)
	}
}
