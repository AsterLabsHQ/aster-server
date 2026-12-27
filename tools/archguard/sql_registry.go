package archguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	yaml "gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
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
	DesiredSHA256           string                         `yaml:"desired_sha256"`
	RuntimeStatusSHA256     string                         `yaml:"runtime_status_sha256"`
	SQLSHA256               string                         `yaml:"sql_sha256"`
	ForeignKeyDeleteActions []foreignKeyDeleteActionChange `yaml:"foreign_key_delete_actions"`
	AddedTables             []archmap.SQLTable             `yaml:"added_tables"`
	AddedForeignKeys        []archmap.SQLForeignKey        `yaml:"added_foreign_keys"`
	RemovedViews            []archmap.SQLView              `yaml:"removed_views"`
	RemovedTables           []archmap.SQLTable             `yaml:"removed_tables"`
	RemovedForeignKeys      []archmap.SQLForeignKey        `yaml:"removed_foreign_keys"`
	RemovedWritePaths       []archmap.SQLWritePath         `yaml:"removed_write_paths"`
	// Later migrations may replace an object without changing its identity.
	ReplacedFunctions []sqlSchemaReplacement[archmap.SQLFunction] `yaml:"replaced_functions"`
	ReplacedTriggers  []sqlSchemaReplacement[archmap.SQLTrigger]  `yaml:"replaced_triggers"`
	Identity          identitySchemaRegister                      `yaml:"identity"`
}

// identitySchemaRegister records the approved replacement of the account and
// sign-in schema against the pre-cutover inventory.
type identitySchemaRegister struct {
	Tables      sqlSchemaDelta[archmap.SQLTable]      `yaml:"tables"`
	Functions   sqlSchemaDelta[archmap.SQLFunction]   `yaml:"functions"`
	Triggers    sqlSchemaDelta[archmap.SQLTrigger]    `yaml:"triggers"`
	ForeignKeys sqlSchemaDelta[archmap.SQLForeignKey] `yaml:"foreign_keys"`
	WritePaths  sqlSchemaDelta[archmap.SQLWritePath]  `yaml:"write_paths"`
}

type sqlSchemaDelta[T any] struct {
	Added    []T                       `yaml:"added,omitempty"`
	Removed  []T                       `yaml:"removed,omitempty"`
	Replaced []sqlSchemaReplacement[T] `yaml:"replaced,omitempty"`
}

type sqlSchemaReplacement[T any] struct {
	Before T `yaml:"before"`
	After  T `yaml:"after"`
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
	owners        map[string]string
	views         map[string][]string
	routines      map[string]bool
	writes        map[string][]string
	recordReads   func(importPath string, sources []string)
	recordEffects func(ast.Node, archmap.RuntimeSQL)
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
	// The generated grants are checked by TestServiceBoundaries. Pin the
	// hand-written readiness views like the other embedded migration assets.
	desired, err := os.ReadFile(filepath.Join(root, archmap.ActiveSchemaPath, "desired.sql"))
	if err != nil {
		return writeRegistry{}, err
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(string(desired), "\r\n", "\n")))) != activeRegister.Schema.DesiredSHA256 {
		return writeRegistry{}, errors.New("desired.sql differs from active_schema.desired_sha256")
	}
	status, err := os.ReadFile(filepath.Join(root, archmap.ActiveSchemaPath, "runtime_status.sql"))
	if err != nil {
		return writeRegistry{}, err
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(string(status), "\r\n", "\n")))) != activeRegister.Schema.RuntimeStatusSHA256 {
		return writeRegistry{}, errors.New("runtime_status.sql differs from active_schema.runtime_status_sha256")
	}
	if err := applyActiveSchemaRegister(&expected, activeRegister.Schema); err != nil {
		return writeRegistry{}, err
	}
	if err := relocateSchemaInventory(&expected); err != nil {
		return writeRegistry{}, err
	}
	if err := applyIdentitySchemaRegister(&expected, activeRegister.Schema.Identity); err != nil {
		return writeRegistry{}, err
	}
	if err := applySQLSchemaDelta("function", &expected.Functions, sqlSchemaDelta[archmap.SQLFunction]{Replaced: activeRegister.Schema.ReplacedFunctions},
		func(routine archmap.SQLFunction) string { return routine.Signature },
		func(archmap.SQLFunction) bool { return true }); err != nil {
		return writeRegistry{}, fmt.Errorf("active_schema: %w", err)
	}
	if err := applySQLSchemaDelta("trigger", &expected.Triggers, sqlSchemaDelta[archmap.SQLTrigger]{Replaced: activeRegister.Schema.ReplacedTriggers},
		triggerIdentity, func(trigger archmap.SQLTrigger) bool {
			return trigger.Owner == "workitem" && trigger.FunctionOwner == "workitem" && trigger.Tier == "B"
		}); err != nil {
		return writeRegistry{}, fmt.Errorf("active_schema: %w", err)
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
	if err := applyStorageSchemaDelta(expected, schema); err != nil {
		return fmt.Errorf("active_schema: %w", err)
	}
	expected.Counts.Tables = len(expected.Tables)
	expected.Counts.ForeignKeys = len(expected.ForeignKeys)
	for _, key := range schema.RemovedForeignKeys {
		if key.Owner != key.ReferencedOwner {
			expected.Counts.CrossDomain--
		}
		if key.MutatesRows() {
			expected.Counts.Referential--
		}
	}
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

// The event log and message tables replace a fixed set of frozen names.
// Only the maintenance paths of those removed tables can disappear with them.
func applyStorageSchemaDelta(expected *archmap.SQLInventory, schema activeSchemaRegister) error {
	retirable := func(owner, table string) bool {
		return owner == "platform" || owner == "workitem" || owner == "eventkit" && archmap.IsRetiredEventTable(table)
	}
	if slices.ContainsFunc(schema.RemovedTables, func(t archmap.SQLTable) bool { return !retirable(t.Owner, t.Name) }) ||
		slices.ContainsFunc(schema.RemovedForeignKeys, func(k archmap.SQLForeignKey) bool { return !retirable(k.Owner, k.Table) }) {
		return errors.New("unapproved table or foreign key removal")
	}
	for _, table := range schema.AddedTables {
		if table.Owner == "eventkit" && !archmap.IsAddedEventTable(table.Name) {
			return fmt.Errorf("unapproved event table %s", table.Name)
		}
	}
	for _, key := range schema.AddedForeignKeys {
		if key.Owner == "eventkit" && !archmap.IsAddedEventTable(key.Table) {
			return fmt.Errorf("unapproved event foreign key on %s", key.Table)
		}
	}
	allowed := func(owner, table string) bool {
		return retirable(owner, table) || owner == "agent" && archmap.IsActiveAgentTable(table) ||
			owner == "views" && slices.Contains([]string{"metric_work_item_status_spans", "metric_status_span_progress"}, table) ||
			owner == "definition" && slices.Contains([]string{"invitation_role_jobs", "project_access_requests"}, table) ||
			owner == "planning" && table == "member_work_times" ||
			owner == "notification" && slices.Contains([]string{"member_agent_notifications", "member_notification_mail_deliveries", "member_notification_preferences", "member_personal_notifications", "member_project_access_notifications"}, table) ||
			owner == "importexport" && table == "record_exports" ||
			owner == "eventkit" && archmap.IsAddedEventTable(table)
	}
	tables := sqlSchemaDelta[archmap.SQLTable]{Added: schema.AddedTables, Removed: schema.RemovedTables}
	keys := sqlSchemaDelta[archmap.SQLForeignKey]{Added: schema.AddedForeignKeys, Removed: schema.RemovedForeignKeys}
	return errors.Join(
		// Runtime readiness is installed from the separately pinned runtime_status.sql.
		applySQLSchemaDelta("view", &expected.Views, sqlSchemaDelta[archmap.SQLView]{Removed: schema.RemovedViews},
			func(v archmap.SQLView) string { return v.Name },
			func(v archmap.SQLView) bool { return v.Name == "runtime_schema_status" }),
		applySQLSchemaDelta("table", &expected.Tables, tables,
			func(t archmap.SQLTable) string { return t.Name },
			func(t archmap.SQLTable) bool { return allowed(t.Owner, t.Name) }),
		applySQLSchemaDelta("foreign key", &expected.ForeignKeys, keys, foreignKeyIdentity,
			func(k archmap.SQLForeignKey) bool { return allowed(k.Owner, k.Table) }),
		applySQLSchemaDelta("maintenance write path", &expected.WritePaths,
			sqlSchemaDelta[archmap.SQLWritePath]{Removed: schema.RemovedWritePaths}, writePathIdentity,
			func(path archmap.SQLWritePath) bool {
				return path.Kind == "maintenance" && len(path.Tables) == 1 && archmap.IsRetiredEventTable(path.Tables[0]) &&
					slices.Contains(schema.RemovedTables, archmap.SQLTable{Name: path.Tables[0], Owner: "eventkit"})
			}),
	)
}

// applyIdentitySchemaRegister applies exact before/after object definitions.
// All unchanged frozen objects still pass through compareSQLInventory.
func applyIdentitySchemaRegister(expected *archmap.SQLInventory, identity identitySchemaRegister) error {
	owners := make(map[string]string)
	for _, table := range append(slices.Clone(expected.Tables), identity.Tables.Added...) {
		owners[table.Name] = table.Owner
	}
	isIdentityPath := func(path archmap.SQLWritePath) bool {
		if path.Kind != "maintenance" || len(path.Tables) == 0 {
			return false
		}
		for _, table := range path.Tables {
			if owners[table] != "identity" {
				return false
			}
		}
		switch path.Source {
		case archmap.ActiveSchemaPath + "/demo.sql", archmap.ActiveSchemaPath + "/migrate.go":
			return path.Entry == "seed-demo"
		default:
			return validateActiveWritePathTarget("identity", path.Source) == nil
		}
	}
	if err := errors.Join(
		applySQLSchemaDelta("table", &expected.Tables, identity.Tables,
			func(table archmap.SQLTable) string { return table.Name },
			func(table archmap.SQLTable) bool { return table.Owner == "identity" }),
		applySQLSchemaDelta("function", &expected.Functions, identity.Functions,
			func(routine archmap.SQLFunction) string { return routine.Signature },
			func(routine archmap.SQLFunction) bool { return routine.Owner == "identity" }),
		applySQLSchemaDelta("trigger", &expected.Triggers, identity.Triggers, triggerIdentity,
			func(trigger archmap.SQLTrigger) bool {
				return trigger.Owner == "identity" && trigger.FunctionOwner == "identity" &&
					(trigger.Tier == "A" || trigger.Tier == "B")
			}),
		applySQLSchemaDelta("foreign key", &expected.ForeignKeys, identity.ForeignKeys, foreignKeyIdentity,
			func(key archmap.SQLForeignKey) bool { return key.Owner == "identity" }),
		applySQLSchemaDelta("maintenance write path", &expected.WritePaths, identity.WritePaths,
			writePathIdentity, isIdentityPath),
	); err != nil {
		return fmt.Errorf("active_schema.identity: %w", err)
	}
	expected.Counts = archmap.SQLCounts{
		Tables: len(expected.Tables), Functions: len(expected.Functions), Triggers: len(expected.Triggers),
		ForeignKeys: len(expected.ForeignKeys), TriggerTier: map[string]int{"A": 0, "B": 0, "C": 0},
	}
	for _, trigger := range expected.Triggers {
		expected.Counts.TriggerTier[trigger.Tier]++
	}
	for _, key := range expected.ForeignKeys {
		if key.Owner != key.ReferencedOwner {
			expected.Counts.CrossDomain++
		}
		if key.MutatesRows() {
			expected.Counts.Referential++
		}
	}
	return nil
}

func applySQLSchemaDelta[T any](kind string, objects *[]T, delta sqlSchemaDelta[T], identity func(T) string, allowed func(T) bool) error {
	if len(delta.Added) == 0 && len(delta.Removed) == 0 && len(delta.Replaced) == 0 {
		return nil
	}
	pending := slices.Clone(*objects)
	seen := map[string]bool{}
	register := func(object T) (string, int, error) {
		key := identity(object)
		if key == "" || seen[key] || !allowed(object) {
			return "", -1, fmt.Errorf("invalid or duplicate %s change %q", kind, key)
		}
		seen[key] = true
		index := slices.IndexFunc(pending, func(candidate T) bool { return identity(candidate) == key })
		return key, index, nil
	}
	for _, object := range delta.Removed {
		key, index, err := register(object)
		if err != nil {
			return err
		}
		if index < 0 || !reflect.DeepEqual(pending[index], object) {
			return fmt.Errorf("removed %s %q does not match its previous definition", kind, key)
		}
		pending = slices.Delete(pending, index, index+1)
	}
	for _, change := range delta.Replaced {
		key, index, err := register(change.Before)
		if err != nil {
			return err
		}
		if index < 0 || !reflect.DeepEqual(pending[index], change.Before) ||
			!allowed(change.After) || identity(change.After) != key || reflect.DeepEqual(change.Before, change.After) {
			return fmt.Errorf("invalid %s replacement %q", kind, key)
		}
		pending[index] = change.After
	}
	for _, object := range delta.Added {
		key, index, err := register(object)
		if err != nil {
			return err
		}
		if index >= 0 {
			return fmt.Errorf("added %s %q already exists", kind, key)
		}
		pending = append(pending, object)
	}
	*objects = pending
	return nil
}

// Tier C trigger definitions were retired before the account cutover.
// Other changes require their own registered definitions.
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
	// The demo space has an explicit policy with no approvers.
	expected.WritePaths = append(expected.WritePaths, archmap.SQLWritePath{
		Kind: "maintenance", Entry: "seed-demo", Function: "SeedDemo", Operation: "insert",
		Tables: []string{"space_access_policies"}, Source: archmap.ActiveSchemaPath + "/demo.sql",
	})
	for index := range expected.WritePaths {
		path := &expected.WritePaths[index]
		switch {
		case path.Kind == "maintenance" && path.Entry == "migrate" &&
			path.Function == "Migrate" && path.Source == archmap.FrozenSchemaPath+"/migrate.go":
			path.Function = "record"
			path.Source = archmap.ActiveSchemaPath + "/migrate/ledger.go"
			expected.WritePaths = append(expected.WritePaths, archmap.SQLWritePath{
				Kind: "maintenance", Entry: "migrate", Function: "complete", Operation: "update",
				Tables: []string{"schema_migrations"}, Source: path.Source,
			})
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
		prefix = "internal/data/"
		policy, ok := classifyPackage(filepath.ToSlash(filepath.Dir(clean)))
		if !ok || policy.sql != SQLOwned || policy.owner != owner {
			return fmt.Errorf("target source %q must reside under a platform-owned data package", targetSource)
		}
	case "eventkit":
		prefix = "internal/data/outbox/"
	default:
		prefix = "internal/data/" + owner + "/"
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
		compareSQLObjects("trigger", frozen.Triggers, active.Triggers, triggerIdentity),
		compareSQLObjects("foreign key", frozen.ForeignKeys, active.ForeignKeys, foreignKeyIdentity),
	)
	if !reflect.DeepEqual(sortSQLWritePaths(frozen.WritePaths), sortSQLWritePaths(active.WritePaths)) {
		problems = append(problems, fmt.Errorf("maintenance or dynamic Go SQL write paths differ from the register"))
	}
	return errors.Join(problems...)
}

func writePathIdentity(path archmap.SQLWritePath) string {
	return strings.Join([]string{path.Kind, path.Entry, path.Function, path.Source, path.Operation,
		strings.Join(path.Tables, ","), path.Resolution}, " ")
}

func triggerIdentity(trigger archmap.SQLTrigger) string {
	return trigger.Table + "." + trigger.Name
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
