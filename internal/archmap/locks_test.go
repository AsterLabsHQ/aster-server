package archmap

import (
	"os"
	"path/filepath"
	"testing"
)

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
