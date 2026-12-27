package archguard

import (
	"os"
	"path/filepath"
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
			original := keys[i]
			for _, timing := range []string{"initially immediate", "initially deferred"} {
				keys[i].Deferrability = timing
				if err := checkForeignKeys(keys); err == nil {
					t.Errorf("%s: accepted %s", table, timing)
				}
			}
			keys[i] = original
			keys[i].Constraint = "other"
			if err := checkForeignKeys(keys); err == nil {
				t.Errorf("%s: accepted a renamed member constraint", table)
			}
			keys[i] = original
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

	t.Run("cross-owner actions", func(t *testing.T) {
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
		for _, action := range []string{"cascade", "set null", "set default"} {
			for _, update := range []bool{false, true} {
				key.OnDelete, key.OnUpdate = action, "no action"
				if update {
					key.OnDelete, key.OnUpdate = key.OnUpdate, action
				}
				if err := checkForeignKeys(append(keys, key)); err == nil || !strings.Contains(err.Error(), key.Table) {
					t.Errorf("accepted new DELETE / UPDATE %s / %s: %v", key.OnDelete, key.OnUpdate, err)
				}
			}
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

	t.Run("calendar seed source", func(t *testing.T) {
		root := t.TempDir()
		const calendar = "internal/data/planning/holiday_calendar.go"
		if err := os.CopyFS(filepath.Join(root, archmap.ActiveSchemaPath), os.DirFS(filepath.Join("../..", archmap.ActiveSchemaPath))); err != nil {
			t.Fatal(err)
		}
		source, err := os.ReadFile(filepath.Join("../..", calendar))
		if err != nil {
			t.Fatal(err)
		}
		check := func(want string) {
			t.Helper()
			got, err := archmap.InspectSQLInventory(root)
			if err == nil {
				err = checkMaintenance(got.WritePaths, registry.owners)
			}
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Fatalf("calendar maintenance: %v, want %q", err, want)
			}
		}
		writePackageFixture(t, root, calendar, string(source))
		check("")
		const insert = "INSERT INTO platform_holiday_calendars (region, year, revision)"
		writePackageFixture(t, root, calendar, strings.Replace(string(source), insert, "INSERT INTO %s (region, year, revision)", 1))
		check("unresolved maintenance write")
		writePackageFixture(t, root, calendar, strings.Replace(string(source), insert, "SELECT 1 --", 1))
		check("missing maintenance write insert platform_holiday_calendars")
		writePackageFixture(t, root, calendar, "package planning")
		writePackageFixture(t, root, "internal/data/workitem/holiday_calendar.go", string(source))
		check("unexpected maintenance write")
	})
}
