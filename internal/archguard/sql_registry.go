package archguard

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"ones.local/backend/internal/archmap"
)

const (
	tableRegistryPath       = "docs/arch/table-ownership-frozen.yaml"
	activeTableRegistryPath = "docs/arch/table-ownership.yaml"
	activeWritePathsPath    = "docs/arch/active-write-paths.yaml"
)

type activeWritePathsRegister struct {
	Version    int                  `yaml:"version"`
	Baseline   string               `yaml:"baseline"`
	Migrations []writePathMigration `yaml:"migrations"`
	Schema     activeSchemaRegister `yaml:"active_schema"`
}

type activeSchemaRegister struct {
	SQLSHA256               string                         `yaml:"sql_sha256"`
	ForeignKeyDeleteActions []foreignKeyDeleteActionChange `yaml:"foreign_key_delete_actions"`
	Migrations              []archmap.SQLMigration         `yaml:"forward_migrations"`
	AddedTables             []archmap.SQLTable             `yaml:"added_tables"`
	AddedForeignKeys        []archmap.SQLForeignKey        `yaml:"added_foreign_keys"`
}

type foreignKeyDeleteActionChange struct {
	Table      string `yaml:"table"`
	Constraint string `yaml:"constraint"`
	From       string `yaml:"from"`
	To         string `yaml:"to"`
}

type writePathMigration struct {
	Kind         string   `yaml:"kind"`
	Entry        string   `yaml:"entry"`
	Owner        string   `yaml:"owner"`
	Operation    string   `yaml:"operation"`
	Tables       []string `yaml:"tables"`
	FromFunction string   `yaml:"from_function"`
	FromSource   string   `yaml:"from_source"`
	ToFunction   string   `yaml:"to_function"`
	ToSource     string   `yaml:"to_source"`
	Retired      bool     `yaml:"retired,omitempty"`
}

type writeRegistry struct {
	owners   map[string]string
	routines map[string]bool
	writes   map[string][]string
}

func checkSQLRegistry(root string) (writeRegistry, error) {
	frozen, err := readSQLRegistry(root, tableRegistryPath)
	if err != nil {
		return writeRegistry{}, err
	}
	activeRegister, err := readActiveWritePathsRegister(root)
	if err != nil {
		return writeRegistry{}, err
	}
	expected, err := applyActiveWritePathMigrations(root, frozen, activeRegister)
	if err != nil {
		return writeRegistry{}, err
	}
	if err := applyActiveSchemaRegister(&expected, activeRegister.Schema); err != nil {
		return writeRegistry{}, err
	}
	if err := relocateSchemaInventory(&expected); err != nil {
		return writeRegistry{}, err
	}
	active, err := archmap.InspectSQLInventory(root)
	if err != nil {
		return writeRegistry{}, fmt.Errorf("active SQL inventory: %w", err)
	}
	if err := compareSQLInventory(expected, active); err != nil {
		return writeRegistry{}, err
	}
	published, err := readSQLRegistry(root, activeTableRegistryPath)
	if err != nil {
		return writeRegistry{}, err
	}
	if err := compareSQLInventory(published, active); err != nil {
		return writeRegistry{}, fmt.Errorf("%s: %w", activeTableRegistryPath, err)
	}
	return indexSQLRegistry(active), nil
}

func applyActiveSchemaRegister(expected *archmap.SQLInventory, schema activeSchemaRegister) error {
	decoded, err := hex.DecodeString(schema.SQLSHA256)
	if err != nil || len(decoded) != 32 || schema.SQLSHA256 != strings.ToLower(schema.SQLSHA256) {
		return errors.New("active_schema requires a lowercase SHA-256 digest")
	}
	expected.SQLSHA256 = schema.SQLSHA256
	expected.Migrations = schema.Migrations
	expected.Tables = append(slices.Clone(expected.Tables), schema.AddedTables...)
	expected.Counts.Tables += len(schema.AddedTables)
	expected.ForeignKeys = append(slices.Clone(expected.ForeignKeys), schema.AddedForeignKeys...)
	expected.Counts.ForeignKeys += len(schema.AddedForeignKeys)
	for _, key := range schema.AddedForeignKeys {
		if key.Owner != key.ReferencedOwner {
			expected.Counts.CrossDomain++
		}
		if key.MutatesRows() {
			expected.Counts.Referential++
		}
	}
	for _, change := range schema.ForeignKeyDeleteActions {
		index := slices.IndexFunc(expected.ForeignKeys, func(key archmap.SQLForeignKey) bool {
			return key.Table == change.Table && key.Constraint == change.Constraint
		})
		if index < 0 || change.From != "cascade" || change.To != "no action" ||
			expected.ForeignKeys[index].OnDelete != change.From {
			return fmt.Errorf("active_schema: unrecognized foreign key delete action change for %s.%s", change.Table, change.Constraint)
		}
		key := &expected.ForeignKeys[index]
		key.OnDelete = change.To
		if !key.MutatesRows() {
			expected.Counts.Referential--
		}
	}
	return retireTierC(expected)
}

// Only the frozen Tier C trigger definitions and their dedicated functions can
// disappear. The regular inventory comparison still checks every survivor.
func retireTierC(expected *archmap.SQLInventory) error {
	wrappers := make(map[string]bool)
	retainedTriggers := make([]archmap.SQLTrigger, 0, len(expected.Triggers))
	for _, trigger := range expected.Triggers {
		if trigger.Tier == "C" {
			wrappers[trigger.Function] = true
			continue
		}
		retainedTriggers = append(retainedTriggers, trigger)
	}
	removedTriggers := len(expected.Triggers) - len(retainedTriggers)
	if removedTriggers != 15 || len(wrappers) != 10 || expected.Counts.TriggerTier["C"] != removedTriggers {
		return fmt.Errorf("unexpected frozen Tier C inventory: %d triggers and %d functions", removedTriggers, len(wrappers))
	}
	retainedFunctions := make([]archmap.SQLFunction, 0, len(expected.Functions)-len(wrappers))
	for _, routine := range expected.Functions {
		if !wrappers[routine.Name] {
			retainedFunctions = append(retainedFunctions, routine)
		}
	}
	for _, trigger := range retainedTriggers {
		if wrappers[trigger.Function] {
			return fmt.Errorf("retained trigger %s references a retired Tier C function", trigger.Name)
		}
	}
	for _, routine := range retainedFunctions {
		for _, callee := range routine.Calls {
			if wrappers[callee] {
				return fmt.Errorf("retained function %s calls retired Tier C function %s", routine.Name, callee)
			}
		}
	}
	expected.Counts.Functions -= len(expected.Functions) - len(retainedFunctions)
	expected.Counts.Triggers -= removedTriggers
	expected.Counts.TriggerTier = maps.Clone(expected.Counts.TriggerTier)
	expected.Counts.TriggerTier["C"] = 0
	expected.Functions = retainedFunctions
	expected.Triggers = retainedTriggers
	return nil
}

// The freeze archive keeps its original layout. The active comparison allows
// only these relocations, while preserving the schema fingerprint and effects.
func relocateSchemaInventory(expected *archmap.SQLInventory) error {
	if expected.SQLFile != archmap.FrozenBaselineSQL {
		return fmt.Errorf("unexpected frozen baseline path %q", expected.SQLFile)
	}
	expected.SQLFile = archmap.ActiveBaselineSQL
	for index := range expected.WritePaths {
		path := &expected.WritePaths[index]
		switch {
		case path.Kind == "maintenance" && path.Entry == "migrate" &&
			path.Function == "Migrate" && path.Source == archmap.FrozenSchemaPath+"/migrate.go":
			path.Source = archmap.ActiveSchemaPath + "/migrate.go"
			if slices.Equal(path.Tables, []string{"schema_migrations"}) {
				path.Function = "applyMigration"
			}
		case path.Kind == "maintenance" && path.Entry == "seed-demo" &&
			path.Function == "SeedDemo" && path.Source == archmap.FrozenSchemaPath+"/demo.sql":
			path.Source = archmap.ActiveSchemaPath + "/demo.sql"
		case path.Kind == "maintenance" && path.Entry == "seed-demo" &&
			path.Function == "ensureFixtureTenantAdmin" && path.Source == archmap.FrozenSchemaPath+"/application_management.go":
			path.Source = archmap.ActiveSchemaPath + "/migrate.go"
		}
	}
	return nil
}

func readSQLRegistry(root, path string) (archmap.SQLInventory, error) {
	var inventory archmap.SQLInventory
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return inventory, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&inventory); err != nil {
		return inventory, fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return inventory, fmt.Errorf("%s must contain one valid YAML document", path)
	}
	if inventory.Version != 1 {
		return inventory, fmt.Errorf("%s has unsupported version %d", path, inventory.Version)
	}
	return inventory, nil
}

func readActiveWritePathsRegister(root string) (activeWritePathsRegister, error) {
	var register activeWritePathsRegister
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(activeWritePathsPath)))
	if err != nil {
		return register, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&register); err != nil {
		return register, fmt.Errorf("%s: %w", activeWritePathsPath, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return register, fmt.Errorf("%s must contain one valid YAML document", activeWritePathsPath)
	}
	if register.Version != 1 {
		return register, fmt.Errorf("%s has unsupported version %d", activeWritePathsPath, register.Version)
	}
	return register, nil
}

func applyActiveWritePathMigrations(root string, frozen archmap.SQLInventory, register activeWritePathsRegister) (archmap.SQLInventory, error) {
	if register.Baseline != frozen.Baseline {
		return archmap.SQLInventory{}, fmt.Errorf("%s baseline %q differs from %s baseline %q",
			activeWritePathsPath, register.Baseline, tableRegistryPath, frozen.Baseline)
	}
	owners := indexSQLRegistry(frozen).owners
	expected := omitSQLPositions(frozen)
	migrated := make([]bool, len(expected.WritePaths))
	retired := make([]bool, len(expected.WritePaths))
	for i, rule := range register.Migrations {
		if rule.Kind == "" || rule.Entry == "" || rule.Owner == "" || rule.Operation == "" || len(rule.Tables) == 0 ||
			rule.FromFunction == "" || rule.FromSource == "" || rule.ToFunction == "" || rule.ToSource == "" {
			return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d] is missing required fields", activeWritePathsPath, i)
		}
		if rule.Retired && rule.Kind != "dynamic-go" {
			return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d]: only dynamic-go write paths may be retired into static SQL", activeWritePathsPath, i)
		}
		if err := validateActiveWritePathTarget(rule.Owner, rule.ToSource); err != nil {
			return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d]: %w", activeWritePathsPath, i, err)
		}
		if rule.Retired {
			info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rule.ToSource)))
			if err != nil || info.IsDir() {
				return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d]: retired target source %q does not exist", activeWritePathsPath, i, rule.ToSource)
			}
		}
		for _, table := range rule.Tables {
			tableOwner, ok := owners[table]
			if !ok {
				return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d]: unknown table %q", activeWritePathsPath, i, table)
			}
			if tableOwner != rule.Owner {
				return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d]: table %q is owned by %q, not %q",
					activeWritePathsPath, i, table, tableOwner, rule.Owner)
			}
		}
		matchedIndex := -1
		for idx, path := range expected.WritePaths {
			if migrated[idx] {
				continue
			}
			if path.Kind == rule.Kind && path.Entry == rule.Entry && path.Function == rule.FromFunction &&
				path.Operation == rule.Operation && path.Source == rule.FromSource && slices.Equal(path.Tables, rule.Tables) {
				matchedIndex = idx
				break
			}
		}
		if matchedIndex < 0 {
			return archmap.SQLInventory{}, fmt.Errorf("%s: migration[%d]: frozen write path %s/%s (%s in %s) for %v not found",
				activeWritePathsPath, i, rule.Kind, rule.Entry, rule.FromFunction, rule.FromSource, rule.Tables)
		}
		migrated[matchedIndex] = true
		if rule.Retired {
			retired[matchedIndex] = true
			continue
		}
		expected.WritePaths[matchedIndex].Function = rule.ToFunction
		expected.WritePaths[matchedIndex].Source = rule.ToSource
	}
	filtered := make([]archmap.SQLWritePath, 0, len(expected.WritePaths))
	for idx, path := range expected.WritePaths {
		if !retired[idx] {
			filtered = append(filtered, path)
		}
	}
	expected.WritePaths = filtered
	return expected, nil
}

func validateActiveWritePathTarget(owner, targetSource string) error {
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(targetSource)))
	if clean != targetSource || strings.Contains(clean, "..") || !strings.HasSuffix(clean, ".go") || strings.HasSuffix(clean, "_test.go") {
		return fmt.Errorf("invalid target source path %q", targetSource)
	}
	var prefix string
	switch owner {
	case "platform":
		prefix = "internal/platform/"
	case "eventkit":
		prefix = "internal/eventkit/"
	default:
		prefix = "internal/domain/" + owner + "/"
	}
	if !strings.HasPrefix(clean, prefix) {
		return fmt.Errorf("target source %q must reside under %s for owner %q", targetSource, prefix, owner)
	}
	return nil
}

func sortSQLWritePaths(paths []archmap.SQLWritePath) []archmap.SQLWritePath {
	sorted := slices.Clone(paths)
	slices.SortFunc(sorted, func(a, b archmap.SQLWritePath) int {
		for _, pair := range [][2]string{
			{a.Kind, b.Kind},
			{a.Entry, b.Entry},
			{a.Source, b.Source},
			{a.Function, b.Function},
			{a.Operation, b.Operation},
			{strings.Join(a.Tables, ","), strings.Join(b.Tables, ",")},
			{a.Resolution, b.Resolution},
		} {
			if cmp := strings.Compare(pair[0], pair[1]); cmp != 0 {
				return cmp
			}
		}
		return 0
	})
	return sorted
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
	if !reflect.DeepEqual(frozen.Migrations, active.Migrations) {
		problems = append(problems, fmt.Errorf("forward SQL migration files, digests, or writes differ from the register"))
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
	if !reflect.DeepEqual(sortSQLWritePaths(frozen.WritePaths), sortSQLWritePaths(active.WritePaths)) {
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
