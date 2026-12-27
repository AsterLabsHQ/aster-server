package archguard

import (
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestOwnership(t *testing.T) {
	inventory, err := archmap.InspectSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	registry := indexSQLRegistry(inventory)
	if err := checkOwnership(inventory, registry); err != nil {
		t.Fatal(err)
	}

	t.Run("assignment keys", func(t *testing.T) {
		for _, table := range []string{"record_node_assignees", "record_assignees", "record_role_assignments"} {
			keys := slices.Clone(inventory.ForeignKeys)
			i := slices.IndexFunc(keys, func(key archmap.SQLForeignKey) bool {
				return key.Table == table && key.Referenced == "project_members"
			})
			if i < 0 {
				t.Fatalf("missing member key on %s", table)
			}
			keys[i].OnDelete = "cascade"
			if err := checkForeignKeys(keys); err == nil || !strings.Contains(err.Error(), table) {
				t.Errorf("%s: allowed member deletion to cascade: %v", table, err)
			}
			keys[i].OnDelete, keys[i].OnUpdate = "no action", "set null"
			if err := checkForeignKeys(keys); err == nil {
				t.Errorf("%s: allowed member update to clear the assignment", table)
			}
			if err := checkForeignKeys(slices.Delete(keys, i, i+1)); err == nil {
				t.Errorf("%s: allowed removal of the member key", table)
			}
		}
	})

	t.Run("cross-owner cascades", func(t *testing.T) {
		keys := slices.Clone(inventory.ForeignKeys)
		i := slices.IndexFunc(keys, func(key archmap.SQLForeignKey) bool {
			return key.Owner != key.ReferencedOwner && key.OnUpdate == "cascade"
		})
		if i < 0 {
			t.Fatal("missing cross-owner update cascade")
		}
		key := keys[i]
		if err := checkForeignKeys(append(keys, key)); err == nil {
			t.Error("accepted duplicate cascade")
		}
		keys[i].Columns = []string{"other_id"}
		if err := checkForeignKeys(keys); err == nil {
			t.Error("accepted cascade on different columns")
		}
		keys[i] = key
		keys[i].OnUpdate = "no action"
		if err := checkForeignKeys(keys); err == nil {
			t.Error("accepted missing update cascade")
		}
		keys[i] = key
		key.Table = "unexpected"
		if err := checkForeignKeys(append(keys, key)); err == nil || !strings.Contains(err.Error(), key.Table) {
			t.Errorf("accepted new cascade: %v", err)
		}
	})

	t.Run("trigger effects", func(t *testing.T) {
		triggers := slices.Clone(inventory.Triggers)
		triggers[0].Writes = []string{"users", "records"}
		if err := checkTriggerWrites(triggers, registry); err == nil || !strings.Contains(err.Error(), triggers[0].Name) {
			t.Errorf("unexpected cross-owner trigger result: %v", err)
		}
		triggers = slices.Clone(inventory.Triggers)
		i := slices.IndexFunc(triggers, func(t archmap.SQLTrigger) bool { return t.FunctionOwner != t.Owner })
		if i < 0 {
			t.Fatal("missing shared trigger")
		}
		triggers[i].MutatesNew = false
		if err := checkTriggerWrites(triggers, registry); err == nil {
			t.Error("allowed a shared function to write outside NEW")
		}
		if err := checkTriggerWrites(slices.Delete(triggers, i, i+1), registry); err == nil {
			t.Error("allowed removal of a shared trigger")
		}
	})

	t.Run("maintenance sites", func(t *testing.T) {
		for _, table := range []string{"tenants", "tenant_admins", "schema_migrations", "platform_holiday_calendars"} {
			paths := slices.Clone(inventory.WritePaths)
			i := slices.IndexFunc(paths, func(p archmap.SQLWritePath) bool {
				return (p.Entry == "seed-demo" || p.Entry == "migrate") && p.Table == table
			})
			if i < 0 {
				t.Fatalf("missing initialization of %s", table)
			}
			extra := paths[i]
			extra.Source = archmap.ActiveSchemaPath + "/unrelated.go:1"
			if err := checkMaintenance(append(paths, extra), registry.owners); err == nil {
				t.Errorf("accepted extra write to %s", table)
			}
			paths[i].Operation = "delete"
			if err := checkMaintenance(paths, registry.owners); err == nil {
				t.Errorf("accepted deletion from %s", table)
			}
			if err := checkMaintenance(slices.Delete(paths, i, i+1), registry.owners); err == nil {
				t.Errorf("accepted missing initialization of %s", table)
			}
		}
		foreign := archmap.SQLWritePath{Source: "internal/data/planning/bootstrap.go:1", Table: "users", Operation: "insert"}
		if err := checkMaintenance(append(inventory.WritePaths, foreign), registry.owners); err == nil {
			t.Error("accepted cross-owner maintenance write")
		}
	})
}
