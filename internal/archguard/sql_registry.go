package archguard

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"ones.local/backend/internal/archmap"
)

const tableRegistryPath = "docs/arch/table-ownership.yaml"

type writeRegistry struct {
	owners   map[string]string
	routines map[string]bool
	writes   map[string][]string
}

func checkSQLRegistry(root string) (writeRegistry, error) {
	if err := validateMigrationFiles(root); err != nil {
		return writeRegistry{}, err
	}
	frozen, err := readSQLRegistry(root)
	if err != nil {
		return writeRegistry{}, err
	}
	active, err := archmap.InspectSQLInventory(root)
	if err != nil {
		return writeRegistry{}, fmt.Errorf("active SQL inventory: %w", err)
	}
	if err := compareSQLInventory(frozen, active); err != nil {
		return writeRegistry{}, err
	}
	return indexSQLRegistry(frozen), nil
}

func validateMigrationFiles(root string) error {
	files, err := os.ReadDir(filepath.Join(root, "internal", "store", "migrations"))
	if err != nil {
		return err
	}
	var migrations []string
	for _, file := range files {
		if !file.IsDir() && filepath.Ext(file.Name()) == ".sql" {
			migrations = append(migrations, file.Name())
		}
	}
	if !slices.Equal(migrations, []string{"0001_baseline.sql"}) {
		return fmt.Errorf("unexpected active migration files %v during the baseline freeze", migrations)
	}
	return nil
}

func readSQLRegistry(root string) (archmap.SQLInventory, error) {
	var inventory archmap.SQLInventory
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(tableRegistryPath)))
	if err != nil {
		return inventory, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&inventory); err != nil {
		return inventory, fmt.Errorf("%s: %w", tableRegistryPath, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return inventory, fmt.Errorf("%s must contain one valid YAML document", tableRegistryPath)
	}
	if inventory.Version != 1 {
		return inventory, fmt.Errorf("%s has unsupported version %d", tableRegistryPath, inventory.Version)
	}
	return inventory, nil
}

func indexSQLRegistry(inventory archmap.SQLInventory) writeRegistry {
	registry := writeRegistry{
		owners:   make(map[string]string, len(inventory.Tables)+1),
		routines: make(map[string]bool, len(inventory.Functions)),
		writes:   make(map[string][]string),
	}
	for _, table := range inventory.Tables {
		registry.owners[table.Name] = table.Owner
	}
	registry.owners[inventory.Ledger.Name] = inventory.Ledger.Owner
	for _, routine := range inventory.Functions {
		registry.routines[routine.Name] = true
		// Names can be overloaded. A call whose argument types are not known
		// statically must respect the writes of every registered overload.
		registry.writes[routine.Name] = append(registry.writes[routine.Name], routine.TransitiveWrites...)
	}
	for name, tables := range registry.writes {
		slices.Sort(tables)
		registry.writes[name] = slices.Compact(tables)
	}
	return registry
}

func compareSQLInventory(frozen, active archmap.SQLInventory) error {
	frozen, active = omitSQLPositions(frozen), omitSQLPositions(active)
	var problems []error
	if frozen.Version != active.Version || frozen.Baseline != active.Baseline || frozen.SQLFile != active.SQLFile {
		problems = append(problems, fmt.Errorf("active SQL inventory has a different schema, version, or freeze commit"))
	}
	if frozen.SQLSHA256 != active.SQLSHA256 {
		problems = append(problems, fmt.Errorf("active %s differs from the registered schema digest", active.SQLFile))
	}
	if !reflect.DeepEqual(frozen.TierPolicy, active.TierPolicy) || !reflect.DeepEqual(frozen.Counts, active.Counts) {
		problems = append(problems, fmt.Errorf("active SQL object counts or trigger tier policy differ from the register"))
	}
	if frozen.Ledger != active.Ledger {
		problems = append(problems, fmt.Errorf("migration ledger ownership differs from the register"))
	}
	problems = append(problems,
		compareSQLObjects("table", frozen.Tables, active.Tables, func(table archmap.SQLTable) string { return table.Name }),
		compareSQLObjects("view", frozen.Views, active.Views, func(view archmap.SQLView) string { return view.Name }),
		compareSQLObjects("function", frozen.Functions, active.Functions, func(routine archmap.SQLFunction) string { return routine.Signature }),
		compareSQLObjects("trigger", frozen.Triggers, active.Triggers, func(trigger archmap.SQLTrigger) string { return trigger.Table + "." + trigger.Name }),
		compareSQLObjects("foreign key", frozen.ForeignKeys, active.ForeignKeys, foreignKeyIdentity),
	)
	if !reflect.DeepEqual(frozen.WritePaths, active.WritePaths) {
		problems = append(problems, fmt.Errorf("maintenance or dynamic Go SQL write paths differ from the register"))
	}
	return errors.Join(problems...)
}

func foreignKeyIdentity(key archmap.SQLForeignKey) string {
	return fmt.Sprintf("%s(%s) %s → %s(%s)", key.Table, strings.Join(key.Columns, ","), key.Constraint,
		key.Referenced, strings.Join(key.ReferencedColumns, ","))
}

func compareSQLObjects[T any](kind string, frozen, active []T, identity func(T) string) error {
	expected := make(map[string]T, len(frozen))
	current := make(map[string]T, len(active))
	var diagnostics []string
	for _, object := range frozen {
		name := identity(object)
		if _, exists := expected[name]; exists || name == "" {
			diagnostics = append(diagnostics, fmt.Sprintf("invalid or duplicate registered %s %q", kind, name))
		}
		expected[name] = object
	}
	for _, object := range active {
		name := identity(object)
		if _, exists := current[name]; exists || name == "" {
			diagnostics = append(diagnostics, fmt.Sprintf("invalid or duplicate active %s %q", kind, name))
		}
		current[name] = object
	}
	for name, object := range current {
		previous, registered := expected[name]
		switch {
		case !registered:
			diagnostics = append(diagnostics, fmt.Sprintf("unregistered active %s %s", kind, name))
		case !reflect.DeepEqual(previous, object):
			diagnostics = append(diagnostics, fmt.Sprintf("active %s %s differs from the register", kind, name))
		}
	}
	for name := range expected {
		if _, exists := current[name]; !exists {
			diagnostics = append(diagnostics, fmt.Sprintf("registered %s %s is missing from the active schema", kind, name))
		}
	}
	if len(diagnostics) == 0 {
		return nil
	}
	slices.Sort(diagnostics)
	return errors.New(strings.Join(diagnostics, "\n"))
}

// Location shifts alone do not change a SQL object's identity or effects.
func omitSQLPositions(inventory archmap.SQLInventory) archmap.SQLInventory {
	inventory.Ledger.Source = ""
	inventory.Tables = slices.Clone(inventory.Tables)
	for index := range inventory.Tables {
		inventory.Tables[index].Source = ""
	}
	inventory.Views = slices.Clone(inventory.Views)
	for index := range inventory.Views {
		inventory.Views[index].Source = ""
	}
	inventory.Functions = slices.Clone(inventory.Functions)
	for index := range inventory.Functions {
		routine := &inventory.Functions[index]
		routine.Source = ""
		routine.Writes = slices.Clone(routine.Writes)
		for write := range routine.Writes {
			routine.Writes[write].Line = 0
		}
		routine.Dynamic = slices.Clone(routine.Dynamic)
		for statement := range routine.Dynamic {
			routine.Dynamic[statement].Line = 0
		}
	}
	inventory.Triggers = slices.Clone(inventory.Triggers)
	for index := range inventory.Triggers {
		inventory.Triggers[index].Source = ""
	}
	inventory.ForeignKeys = slices.Clone(inventory.ForeignKeys)
	for index := range inventory.ForeignKeys {
		inventory.ForeignKeys[index].Source = ""
	}
	inventory.WritePaths = slices.Clone(inventory.WritePaths)
	for index := range inventory.WritePaths {
		path := &inventory.WritePaths[index]
		if end := strings.LastIndexByte(path.Source, ':'); end >= 0 {
			path.Source = path.Source[:end]
		}
	}
	return inventory
}
