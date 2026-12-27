package archguard

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestSQLRegistryRequiresExactFunctionReplacement(t *testing.T) {
	before := archmap.SQLFunction{Name: "f", Signature: "f()", Owner: "eventkit", Language: "sql", DefinitionSHA256: "old", Reads: []string{"records"}}
	after := before
	after.Language, after.DefinitionSHA256 = "plpgsql", "new"
	replace := func(change sqlSchemaReplacement[archmap.SQLFunction]) (archmap.SQLInventory, error) {
		inventory := archmap.SQLInventory{Functions: []archmap.SQLFunction{before}}
		err := applySQLSchemaDelta("function", &inventory.Functions,
			sqlSchemaDelta[archmap.SQLFunction]{Replaced: []sqlSchemaReplacement[archmap.SQLFunction]{change}},
			func(fn archmap.SQLFunction) string { return fn.Signature }, func(archmap.SQLFunction) bool { return true })
		return inventory, err
	}
	expected, err := replace(sqlSchemaReplacement[archmap.SQLFunction]{Before: before, After: after})
	if err != nil || !reflect.DeepEqual(expected.Functions[0], after) {
		t.Fatalf("replacement = %+v, %v", expected.Functions, err)
	}
	stale, renamed := before, after
	stale.DefinitionSHA256, renamed.Signature = "stale", "g()"
	for name, change := range map[string]sqlSchemaReplacement[archmap.SQLFunction]{
		"stale":   {Before: stale, After: after},
		"renamed": {Before: before, After: renamed},
		"no-op":   {Before: before, After: before},
	} {
		if _, err := replace(change); err == nil {
			t.Errorf("accepted %s replacement", name)
		}
	}
	// Changes in dependencies must match the registered final definition.
	owner, reads := after, after
	owner.Owner, reads.Reads = "definition", []string{"projects"}
	for _, drift := range []archmap.SQLFunction{owner, reads} {
		if err := compareSQLInventory(expected, archmap.SQLInventory{Functions: []archmap.SQLFunction{drift}}); err == nil {
			t.Errorf("accepted unregistered function change: %+v", drift)
		}
	}
}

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

func TestProjectAccessSchemaOwners(t *testing.T) {
	for _, table := range []archmap.SQLTable{
		{Name: "project_access_requests", Owner: "definition"},
		{Name: "member_project_access_notifications", Owner: "notification"},
	} {
		var inventory archmap.SQLInventory
		if err := applyStorageSchemaDelta(&inventory, activeSchemaRegister{AddedTables: []archmap.SQLTable{table}}); err != nil {
			t.Fatal(err)
		}
		if table.Owner == "definition" {
			table.Owner = "notification"
		} else {
			table.Owner = "definition"
		}
		if err := applyStorageSchemaDelta(&archmap.SQLInventory{}, activeSchemaRegister{AddedTables: []archmap.SQLTable{table}}); err == nil {
			t.Fatalf("accepted wrong owner for %s", table.Name)
		}
	}
}

func TestStorageSchemaRemovesOnlyExactReadinessView(t *testing.T) {
	status := archmap.SQLView{Name: "runtime_schema_status", Reads: []string{"runtime_table_write_policy"}}
	policy := archmap.SQLView{Name: "runtime_table_write_policy"}
	for _, removed := range []archmap.SQLView{policy, {Name: status.Name}, status} {
		inventory := archmap.SQLInventory{Views: []archmap.SQLView{status, policy}}
		err := applyStorageSchemaDelta(&inventory, activeSchemaRegister{RemovedViews: []archmap.SQLView{removed}})
		if reflect.DeepEqual(removed, status) {
			if err != nil || !reflect.DeepEqual(inventory.Views, []archmap.SQLView{policy}) {
				t.Fatalf("readiness view removal left %+v, %v", inventory.Views, err)
			}
		} else if err == nil {
			t.Fatalf("allowed unreviewed removal of %+v", removed)
		}
	}
}
