package archguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestSQLRegistryRejectsUnregisteredTriggerReplacement(t *testing.T) {
	root := copyArchitectureFixture(t)
	const path = archmap.ActiveSchemaPath + "/migrations/0025_work_item_termination.sql"
	source, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	writePackageFixture(t, root, path, string(source)+`
CREATE OR REPLACE TRIGGER records_sync_field_clocks AFTER INSERT ON records
    FOR EACH ROW EXECUTE FUNCTION sync_record_field_clocks();
`)
	_, err = checkSQLRegistry(root)
	if err == nil || !strings.Contains(err.Error(), "active trigger records.records_sync_field_clocks differs from the register") {
		t.Fatalf("expected trigger drift for an unregistered replacement, got %v", err)
	}
}
