package archmap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockInventoryIncludesActiveMigrationsAndRuntimeSource(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"cmd", "internal/archmap", "internal/domain/workitem", filepath.Dir(ActiveBaselineSQL)} {
		if err := os.MkdirAll(filepath.Join(root, path), 0755); err != nil {
			t.Fatal(err)
		}
	}
	migration := filepath.ToSlash(filepath.Join(filepath.Dir(ActiveBaselineSQL), "0002_example.sql"))
	for path, source := range map[string]string{
		migration:                              "SELECT pg_advisory_xact_lock(42);\n",
		"internal/domain/workitem/commands.go": "package workitem\nconst query = `SELECT id FROM records FOR NO KEY UPDATE`\n",
		"internal/archmap/sql_tokens.go":       "package archmap\nconst parserError = `LOCK TABLE requires a target`\n",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var report strings.Builder
	if err := WriteLockInventory(root, &report); err != nil {
		t.Fatal(err)
	}
	text := report.String()
	if !strings.Contains(text, "../../"+migration+"#L1") ||
		!strings.Contains(text, "../../internal/domain/workitem/commands.go#L2") ||
		strings.Contains(text, "parserError") {
		t.Fatalf("unexpected current lock inventory:\n%s", text)
	}
}

func TestGoLockInventoryPreservesSQLAndCursorLocations(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fixture.go")
	source := "package probe\n\n" +
		"// SELECT FOR UPDATE inside a Go comment\n" +
		"const selectRows = `SELECT id FROM projects\n" +
		"ORDER BY id\nFOR NO KEY UPDATE SKIP LOCKED`\n\n" +
		"func encodePlanCursor() string { return \"\" }\n" +
		"func claim() string { return \"SELECT pg_advisory_xact_lock(1)\" }\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	locks, cursors, err := inspectGoLocks(root, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(locks) != 2 || locks[0] != (lockSite{"fixture.go", "selectRows", "FOR NO KEY UPDATE SKIP LOCKED", 6}) ||
		locks[1] != (lockSite{"fixture.go", "claim", "pg_advisory_xact_lock(1)", 9}) {
		t.Fatalf("incorrect explicit lock locations: %+v", locks)
	}
	if len(cursors) != 1 || cursors[0] != (cursorSite{"fixture.go", "encodePlanCursor", 8}) {
		t.Fatalf("incorrect cursor locations: %+v", cursors)
	}
}
