package archmap

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	yaml "gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const (
	FrozenSchemaPath  = "internal/store"
	ActiveSchemaPath  = "internal/data/schema"
	FrozenBaselineSQL = FrozenSchemaPath + "/migrations/0001_baseline.sql"
	ActiveBaselineSQL = ActiveSchemaPath + "/migrations/0001_baseline.sql"
	InfraTemplateSQL  = ActiveSchemaPath + "/template/0001_infra.sql"
	sqlFreeze         = "0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5"
)

type SQLInventory struct {
	LockColumns map[string]string `yaml:"-"`
	lockTables  map[string][]sqlDefinition
	Version     int               `yaml:"version"`
	Baseline    string            `yaml:"baseline"`
	SQLFile     string            `yaml:"sql_file"`
	SQLSHA256   string            `yaml:"sql_sha256"`
	TierPolicy  map[string]string `yaml:"tier_policy"`
	Counts      SQLCounts         `yaml:"counts"`
	Tables      []SQLTable        `yaml:"tables"`
	Ledger      SQLTable          `yaml:"migration_ledger"`
	Views       []SQLView         `yaml:"views"`
	Functions   []SQLFunction     `yaml:"functions"`
	Triggers    []SQLTrigger      `yaml:"triggers"`
	ForeignKeys []SQLForeignKey   `yaml:"foreign_keys"`
	WritePaths  []SQLWritePath    `yaml:"initialization_rebuild_and_dynamic_go_paths"`

	// Predicate indexes, defaults and checks can call application routines
	// implicitly during DML. Only the service inventory needs these edges.
	writeCalls  map[string][]string
	writePolicy map[string]string
}

type SQLCounts struct {
	Tables      int            `yaml:"application_tables"`
	Functions   int            `yaml:"functions"`
	Triggers    int            `yaml:"triggers"`
	TriggerTier map[string]int `yaml:"trigger_tiers"`
	ForeignKeys int            `yaml:"foreign_keys"`
	CrossDomain int            `yaml:"cross_domain_foreign_keys"`
	Referential int            `yaml:"foreign_keys_with_mutating_action"`
}

type SQLTable struct {
	Name   string `yaml:"name"`
	Owner  string `yaml:"owner"`
	Source string `yaml:"source"`
}

type SQLView struct {
	Name   string   `yaml:"name"`
	Source string   `yaml:"source"`
	Reads  []string `yaml:"reads,omitempty"`
	Calls  []string `yaml:"calls,omitempty"`
}

type SQLFunction struct {
	Name             string       `yaml:"name"`
	Signature        string       `yaml:"signature"`
	Owner            string       `yaml:"owner"`
	Source           string       `yaml:"source"`
	Language         string       `yaml:"language"`
	DefinitionSHA256 string       `yaml:"definition_sha256"`
	Reads            []string     `yaml:"reads,omitempty"`
	Calls            []string     `yaml:"calls,omitempty"`
	Writes           []SQLWrite   `yaml:"writes,omitempty"`
	TransitiveWrites []string     `yaml:"transitive_write_tables,omitempty"`
	MutatesNew       bool         `yaml:"mutates_new_row,omitempty"`
	Dynamic          []SQLDynamic `yaml:"dynamic_sql,omitempty"`
	privileges       RuntimeSQL
}

type SQLDynamic struct {
	Line     int      `yaml:"line"`
	Template string   `yaml:"template"`
	Reads    []string `yaml:"reads,omitempty"`
	Writes   []string `yaml:"writes,omitempty"`
	Calls    []string `yaml:"calls,omitempty"`
}

type SQLTrigger struct {
	Name             string   `yaml:"name"`
	Table            string   `yaml:"table"`
	Owner            string   `yaml:"owner"`
	Function         string   `yaml:"function"`
	FunctionOwner    string   `yaml:"function_owner"`
	Tier             string   `yaml:"tier"`
	Source           string   `yaml:"source"`
	DefinitionSHA256 string   `yaml:"definition_sha256"`
	Events           string   `yaml:"events"`
	Scope            string   `yaml:"scope"`
	MutatesNew       bool     `yaml:"mutates_new_row,omitempty"`
	Writes           []string `yaml:"write_tables,omitempty"`
	whenCalls        []string
}

type SQLForeignKey struct {
	Table             string   `yaml:"table"`
	Owner             string   `yaml:"owner"`
	Columns           []string `yaml:"columns"`
	Constraint        string   `yaml:"constraint,omitempty"`
	Referenced        string   `yaml:"references"`
	ReferencedOwner   string   `yaml:"referenced_owner"`
	ReferencedColumns []string `yaml:"referenced_columns,omitempty"`
	OnDelete          string   `yaml:"on_delete"`
	OnUpdate          string   `yaml:"on_update"`
	DeleteSets        []string `yaml:"delete_sets,omitempty"`
	Deferrability     string   `yaml:"deferrability,omitempty"`
	Source            string   `yaml:"source"`
}

// MutatesRows reports whether a parent update or delete writes child rows.
func (key SQLForeignKey) MutatesRows() bool {
	return mutatingSQLAction(key.OnDelete) || mutatingSQLAction(key.OnUpdate)
}

func WriteSQLInventory(sourceRoot string, output io.Writer) error {
	return writeSQLInventory(sourceRoot, output, false)
}

func WriteFrozenSQLInventory(sourceRoot string, output io.Writer) error {
	return writeSQLInventory(sourceRoot, output, true)
}

func writeSQLInventory(sourceRoot string, output io.Writer, frozen bool) error {
	inventory, err := inspectSQLInventory(sourceRoot, frozen, false)
	if err != nil {
		return err
	}
	description := "the active PostgreSQL baseline"
	if frozen {
		description = "the frozen PostgreSQL baseline"
	}
	if _, err := fmt.Fprintf(output, "# Generated by cmd/archmap from %s and explicit ownership rules.\n", description); err != nil {
		return err
	}
	encoder := yaml.NewEncoder(output)
	encoder.SetIndent(2)
	if err := encoder.Encode(inventory); err != nil {
		return err
	}
	return encoder.Close()
}

type sqlDefinition struct {
	name    string
	file    string
	tokens  []sqlToken
	start   int
	service bool
}

func (definition sqlDefinition) location(line int) string {
	return sqlFileAt(definition.file, line)
}

func InspectSQLInventory(sourceRoot string) (SQLInventory, error) {
	return inspectSQLInventory(sourceRoot, false, false)
}

// InspectServiceSQLInventory uses the runtime relation scanner. The ownership
// inventories retain their original read semantics (including DELETE targets)
// so their frozen and active comparisons remain reproducible.
func InspectServiceSQLInventory(sourceRoot string) (SQLInventory, error) {
	return inspectSQLInventory(sourceRoot, false, true)
}

type sqlReadScanner func([]sqlToken, map[string]bool) []string

var migrationFilename = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+\.sql$`)

// Each database starts at 0001. A service's tables and versions belong to
// its own database and must never enter the shared ownership inventory.
func migrationChain(root, dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries { // ReadDir sorts by filename.
		name := entry.Name()
		if !entry.Type().IsRegular() || !migrationFilename.MatchString(name) ||
			!strings.HasPrefix(name, fmt.Sprintf("%04d_", len(paths)+1)) {
			return nil, fmt.Errorf("unexpected SQL migration %s/%s: expected %04d_<slug>.sql", dir, name, len(paths)+1)
		}
		source, err := os.ReadFile(filepath.Join(root, dir, name))
		if err != nil {
			return nil, err
		}
		if err := checkMigrationFile(dir+"/"+name, string(source)); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", dir, name, err)
		}
		paths = append(paths, dir+"/"+name)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s: missing first migration", dir)
	}
	return paths, nil
}

// The immutable shared 0002 reads the baseline checksum inside a DO block
// and uses EXECUTE for a schema-qualified REVOKE. Match its LF digest, never
// its name alone, so no edited or appended SQL inherits the exception.
const grantUpgradeSHA256 = "7598f92b0d9ad4d3c9f9b0c6fa4399bb1d9dd677fbc87170b5225da910917a88"

func checkMigrationFile(file, source string) error {
	options, _, err := migrate.ParseHeader(source)
	if err != nil {
		return err
	}
	version := options["template-version"]
	if version != "" && version != "1" {
		return fmt.Errorf("unknown template version %q", version)
	}
	if strings.HasPrefix(file, ActiveSchemaPath+"/migrations/") && version != "" {
		return fmt.Errorf("shared migrations cannot install a service template")
	}
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return err
	}
	statements := 0
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		statement := tokens[start:end]
		start = end + 1
		if len(statement) == 0 {
			continue
		}
		statements++
		switch statement[0].value {
		case "begin", "end", "start", "abort", "commit", "rollback":
			return fmt.Errorf("line %d: migration cannot control its transaction", statement[0].line)
		case "prepare":
			if sqlIs(statement, 1, "transaction") {
				return fmt.Errorf("line %d: prepared transaction in migration", statement[0].line)
			}
		case "execute":
			return fmt.Errorf("line %d: EXECUTE in migration", statement[0].line)
		case "do":
			if fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(source, "\r\n", "\n")))) == grantUpgradeSHA256 {
				continue
			}
		}
		if err := checkMigrationLedger(file, statement, false); err != nil {
			return err
		}
	}
	if options["no-transaction"] == "true" && statements != 1 {
		return fmt.Errorf("concurrent migration requires exactly one statement")
	}
	templateFilename := strings.HasSuffix(file, "/0001_infra.sql")
	if file == InfraTemplateSQL || templateFilename || version == "1" {
		if !templateFilename {
			return fmt.Errorf("template must be named 0001_infra.sql")
		}
		const digest = "784f96962eb494801a3d3b8148a528635a8d898bdb60b8c07883b7dded6e3ef2"
		source = strings.ReplaceAll(source, "\r\n", "\n")
		if !strings.HasPrefix(source, "-- aster:template-version=1\n") || fmt.Sprintf("%x", sha256.Sum256([]byte(source))) != digest {
			return fmt.Errorf("immutable template changed")
		}
	}
	return nil
}

// Templates are copied into a service's own chain. Validate the original as
// migration SQL, but never count its objects or digest in the shared inventory.
func checkInfraTemplate(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, InfraTemplateSQL))
	if err != nil {
		return err
	}
	if err := checkMigrationFile(InfraTemplateSQL, string(raw)); err != nil {
		return fmt.Errorf("%s: %w", InfraTemplateSQL, err)
	}
	return nil
}

func checkMigrationLedger(file string, statement []sqlToken, procedure bool) error {
	// Preserve the frozen baseline's status projection. A writable CTE
	// must not acquire the same exception as a plain ledger read.
	readOnly := !procedure && sqlIs(statement, 0, "create", "view", "runtime_schema_status") && len(sqlWrites(statement)) == 0
	for i, tok := range statement {
		if tok.is("\\") {
			return fmt.Errorf("line %d: migration cannot use psql commands", tok.line)
		}
		if !readOnly && tok.name() && tok.value == "schema_migrations" {
			return fmt.Errorf("line %d: migration ledger belongs to schema/migrate", tok.line)
		}
		if procedure && dynamicExecuteAt(statement, i) {
			return fmt.Errorf("line %d: dynamic SQL in migration", tok.line)
		}
		if !tok.is("do") && !tok.is("create") {
			continue
		}
		body, err := sqlProcedureBody(file, statement[i:])
		if err != nil {
			return err
		}
		if len(body) != 0 {
			if err := checkMigrationLedger(file, body, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func sharedMigrationPaths(root string) ([]string, error) {
	paths, err := migrationChain(root, ActiveSchemaPath+"/migrations")
	if err != nil {
		return nil, err
	}
	if paths[0] != ActiveBaselineSQL {
		return nil, fmt.Errorf("shared migrations must start with %s", ActiveBaselineSQL)
	}
	if err := checkInfraTemplate(root); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(root, ActiveSchemaPath))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "migrations" || entry.Name() == "template" {
			continue
		}
		dir := ActiveSchemaPath + "/" + entry.Name() + "/migrations"
		if _, err := migrationChain(root, dir); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	return paths, nil
}

func inspectSQLInventory(sourceRoot string, frozen, service bool) (SQLInventory, error) {
	reads := sqlReads
	if service {
		reads = serviceSQLReads
	}
	schemaPath, baselinePath := ActiveSchemaPath, ActiveBaselineSQL
	if frozen {
		schemaPath, baselinePath = FrozenSchemaPath, FrozenBaselineSQL
	}
	paths := []string{baselinePath}
	if !frozen {
		var err error
		paths, err = sharedMigrationPaths(sourceRoot)
		if err != nil {
			return SQLInventory{}, err
		}
	}
	tableOwners, err := sqlTableOwners()
	if err != nil {
		return SQLInventory{}, err
	}
	routineOwners, err := invertSQLGroups(sqlRoutineGroups)
	if err != nil {
		return SQLInventory{}, err
	}
	tiers, err := invertSQLGroups(sqlTriggerTiers)
	if err != nil {
		return SQLInventory{}, err
	}
	if !frozen {
		delete(tableOwners, "project_attachments")
		tableOwners["record_file_bindings"] = "workitem"
		tableOwners["record_exports"] = "importexport"
		tableOwners["record_batches"] = "workitem"
		tableOwners["sprint_scope_entries"] = "workitem"
		tableOwners["record_moves"] = "workitem"
		tableOwners["record_presets"] = "workitem"
		tableOwners["record_comment_files"] = "workitem"
		tableOwners["record_comment_reactions"] = "workitem"
		tableOwners["record_development_links"] = "workitem"
		for _, name := range strings.Fields(retiredEventTables) {
			delete(tableOwners, name)
		}
		for _, name := range addedEventTables {
			tableOwners[name] = "eventkit"
		}
		tableOwners["metric_work_item_status_spans"] = "views"
		tableOwners["metric_status_span_progress"] = "views"
		tableOwners["invitation_role_jobs"] = "definition"
		tableOwners["project_access_requests"] = "definition"
		tableOwners["member_work_times"] = "planning"
		for _, name := range []string{"member_agent_notifications", "member_notification_mail_deliveries", "member_notification_preferences", "member_personal_notifications", "member_project_access_notifications"} {
			tableOwners[name] = "notification"
		}
		for _, name := range activePlatformTables {
			tableOwners[name] = "platform"
		}
		for _, name := range activeAgentTables {
			tableOwners[name] = "agent"
		}
		for _, name := range activeIdentityTables {
			tableOwners[name] = "identity"
		}
		for _, name := range retiredIdentityTables {
			delete(tableOwners, name)
		}
		for _, name := range activeIdentityRoutines {
			routineOwners[name] = "identity"
		}
		for _, name := range retiredIdentityRoutines {
			delete(routineOwners, name)
		}
		for _, name := range retiredIdentityTriggers {
			delete(tiers, name)
		}
		for name, tier := range activeIdentityTriggerTiers {
			tiers[name] = tier
		}
		for name, tier := range tiers {
			if tier == "C" {
				delete(tiers, name)
			}
		}
		for _, name := range strings.Fields(retiredTierCRoutines) {
			delete(routineOwners, name)
		}
	}
	inventory := SQLInventory{
		Version: 1, Baseline: sqlFreeze, SQLFile: baselinePath,
		TierPolicy: sqlTriggerTierDescriptions,
		Counts:     SQLCounts{TriggerTier: map[string]int{"A": 0, "B": 0, "C": 0}},
	}
	var tables, views, functions, triggers, alterTables, indexes []sqlDefinition
	hash := sha256.New()
	for _, path := range paths {
		source, err := os.ReadFile(filepath.Join(sourceRoot, filepath.FromSlash(path)))
		if err != nil {
			return SQLInventory{}, err
		}
		canonicalSQL := strings.ReplaceAll(string(source), "\r\n", "\n")
		// Preserve the published one-file digest. Frame each file with its
		// name and byte count once the inventory covers multiple migrations.
		if len(paths) > 1 {
			fmt.Fprintf(hash, "%s:%d:", path, len(canonicalSQL))
		}
		io.WriteString(hash, canonicalSQL)
		tokens, err := tokenizeSQL(canonicalSQL, 1)
		if err != nil {
			return SQLInventory{}, fmt.Errorf("%s: %w", path, err)
		}
		for start := 0; start < len(tokens); {
			end := sqlStatementEnd(tokens, start)
			statement := tokens[start:end]
			start = end + 1
			if len(statement) == 0 {
				continue
			}
			nameIndex := 2
			var destinations *[]sqlDefinition
			switch {
			case sqlIs(statement, 0, "create", "table"):
				destinations = &tables
				if sqlIs(statement, 2, "if", "not", "exists") {
					nameIndex = 5
				}
			case sqlIs(statement, 0, "drop", "table"):
				name, next := sqlNameAt(statement, 2)
				matches := func(d sqlDefinition) bool { return d.name == SQLReadName(name) }
				if name == "" || next != len(statement) || !slices.ContainsFunc(tables, matches) {
					return SQLInventory{}, fmt.Errorf("%s: expected DROP TABLE of one known table", sqlFileAt(path, statement[0].line))
				}
				tables = slices.DeleteFunc(tables, matches)
				alterTables = slices.DeleteFunc(alterTables, matches)
				indexes = slices.DeleteFunc(indexes, matches)
			case sqlIs(statement, 0, "create", "view"):
				destinations = &views
			case sqlIs(statement, 0, "create", "or", "replace", "view"):
				destinations, nameIndex = &views, 4
			case sqlIs(statement, 0, "create", "function"):
				destinations = &functions
			case sqlIs(statement, 0, "create", "or", "replace", "function"):
				destinations, nameIndex = &functions, 4
			case sqlIs(statement, 0, "create", "trigger"):
				destinations = &triggers
			case sqlIs(statement, 0, "create", "or", "replace", "trigger"):
				destinations, nameIndex = &triggers, 4
			case sqlIs(statement, 0, "create", "constraint", "trigger"):
				destinations, nameIndex = &triggers, 3
			case sqlIs(statement, 0, "alter", "table"):
				destinations = &alterTables
				if sqlIs(statement, 2, "only") {
					nameIndex = 3
				}
			case service && (sqlIs(statement, 0, "create", "index") || sqlIs(statement, 0, "create", "unique", "index")):
				destinations = &indexes
				for nameIndex < len(statement) && !sqlIs(statement, nameIndex, "on") {
					nameIndex++
				}
				nameIndex++
				if sqlIs(statement, nameIndex, "only") {
					nameIndex++
				}
			}
			if destinations != nil {
				name, next := sqlNameAt(statement, nameIndex)
				if name == "" {
					return SQLInventory{}, fmt.Errorf("%s: missing SQL object name", sqlFileAt(path, statement[0].line))
				}
				if destinations == &alterTables && (sqlIs(statement, next, "rename", "to") || sqlIs(statement, next, "rename", "constraint")) {
					if err := renameSQLTableObject(SQLReadName(name), statement[next:], tables, alterTables, indexes); err != nil {
						return SQLInventory{}, fmt.Errorf("%s: %w", sqlFileAt(path, statement[0].line), err)
					}
					continue
				}
				*destinations = append(*destinations, sqlDefinition{name: SQLReadName(name), file: path, tokens: statement, start: next, service: service})
			}
		}
	}
	inventory.SQLSHA256 = fmt.Sprintf("%x", hash.Sum(nil))
	knownTables := make(map[string]bool)
	for _, definition := range tables {
		owner := tableOwners[definition.name]
		if owner == "" || knownTables[definition.name] {
			return SQLInventory{}, fmt.Errorf("missing or duplicate ownership for table %s", definition.name)
		}
		knownTables[definition.name] = true
		inventory.Tables = append(inventory.Tables, SQLTable{
			Name: definition.name, Owner: owner, Source: definition.location(definition.tokens[0].line),
		})
	}
	if err := verifySQLPolicy(knownTables, tableOwners, "table"); err != nil {
		return SQLInventory{}, err
	}
	knownRelations := make(map[string]bool, len(tables)+len(views))
	for table := range knownTables {
		knownRelations[table] = true
	}
	for _, definition := range views {
		knownRelations[definition.name] = true
	}
	knownRoutines := make(map[string]bool)
	for _, definition := range functions {
		knownRoutines[definition.name] = true
	}
	if err := verifySQLPolicy(knownRoutines, routineOwners, "function"); err != nil {
		return SQLInventory{}, err
	}
	if service {
		inventory.lockTables = make(map[string][]sqlDefinition)
		for name := range sequenceFunctions {
			knownRoutines[name] = true
		}
		inventory.writeCalls = make(map[string][]string)
		for _, definition := range slices.Concat(tables, alterTables, indexes) {
			inventory.lockTables[definition.name] = append(inventory.lockTables[definition.name], definition)
			calls := sqlRoutineCalls(definition.tokens[definition.start:], knownRoutines)
			if len(calls) > 0 {
				inventory.writeCalls[definition.name] = append(inventory.writeCalls[definition.name], calls...)
			}
		}
	}
	for _, definition := range views {
		body := definition.tokens[definition.start:]
		if service && definition.name == "runtime_table_write_policy" {
			inventory.writePolicy = make(map[string]string)
			// VALUES ('relation'::name, NULL::name | 'column'::name).
			for i, tok := range body {
				if tok.kind != sqlLiteral || !knownTables[tok.value] || !sqlIs(body, i+1, ":", ":", "name", ",") {
					continue
				}
				column := ""
				if body[i+5].kind == sqlLiteral {
					column = body[i+5].value
				}
				inventory.writePolicy[tok.value] = column
			}
		}
		view := SQLView{
			Name: definition.name, Source: definition.location(definition.tokens[0].line),
			Reads: reads(body, knownRelations), Calls: sqlRoutineCalls(body, knownRoutines),
		}
		// A migration can replace a view. The last definition is the active one.
		index := slices.IndexFunc(inventory.Views, func(v SQLView) bool { return v.Name == view.Name })
		if index < 0 {
			inventory.Views = append(inventory.Views, view)
		} else if sqlIs(definition.tokens, 0, "create", "or", "replace", "view") {
			inventory.Views[index] = view
		} else {
			return SQLInventory{}, fmt.Errorf("duplicate view %s", view.Name)
		}
	}
	for _, definition := range functions {
		routine, err := inspectSQLFunction(definition, routineOwners[definition.name], knownRelations, knownRoutines, reads)
		if err != nil {
			return SQLInventory{}, err
		}
		// A later migration can define a function again; the last definition counts.
		if index := slices.IndexFunc(inventory.Functions, func(earlier SQLFunction) bool { return earlier.Signature == routine.Signature }); index >= 0 {
			inventory.Functions[index] = routine
			continue
		}
		inventory.Functions = append(inventory.Functions, routine)
	}
	allWrites := collectSQLRoutineWrites(inventory.Functions)
	newRowWrites := make(map[string]bool)
	for index := range inventory.Functions {
		routine := &inventory.Functions[index]
		routine.TransitiveWrites = allWrites[routine.Name]
		if routine.MutatesNew {
			newRowWrites[routine.Name] = true
		}
	}
	knownTriggers := make(map[string]bool)
	for _, definition := range triggers {
		trigger, err := inspectSQLTrigger(definition, tableOwners, routineOwners, tiers, allWrites, newRowWrites)
		if err != nil {
			return SQLInventory{}, err
		}
		if service {
			trigger.whenCalls = triggerWhenCalls(definition.tokens, knownRoutines)
		}
		if knownTriggers[trigger.Name] {
			// Tier policy uses the name alone, but replacements are local to a table.
			index := slices.IndexFunc(inventory.Triggers, func(previous SQLTrigger) bool {
				return previous.Table == trigger.Table && previous.Name == trigger.Name
			})
			if index < 0 || !sqlIs(definition.tokens, 0, "create", "or", "replace", "trigger") {
				return SQLInventory{}, fmt.Errorf("ambiguous trigger name %s", trigger.Name)
			}
			inventory.Triggers[index] = trigger
			continue
		}
		knownTriggers[trigger.Name] = true
		inventory.Triggers = append(inventory.Triggers, trigger)
		inventory.Counts.TriggerTier[trigger.Tier]++
	}
	if err := verifySQLPolicy(knownTriggers, tiers, "trigger"); err != nil {
		return SQLInventory{}, err
	}
	for _, definition := range append(tables, alterTables...) {
		keys, err := inspectSQLForeignKeys(definition, tableOwners)
		if err != nil {
			return SQLInventory{}, err
		}
		for _, key := range keys {
			if key.Owner != key.ReferencedOwner {
				inventory.Counts.CrossDomain++
			}
			if key.MutatesRows() {
				inventory.Counts.Referential++
			}
		}
		inventory.ForeignKeys = append(inventory.ForeignKeys, keys...)
	}
	inventory.Counts.Tables = len(inventory.Tables)
	inventory.Counts.Functions = len(inventory.Functions)
	inventory.Counts.Triggers = len(inventory.Triggers)
	inventory.Counts.ForeignKeys = len(inventory.ForeignKeys)
	slices.SortFunc(inventory.Tables, func(a, b SQLTable) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(inventory.Functions, func(a, b SQLFunction) int { return strings.Compare(a.Signature, b.Signature) })
	slices.SortFunc(inventory.Triggers, func(a, b SQLTrigger) int { return strings.Compare(a.Name, b.Name) })
	inventory.Ledger, inventory.WritePaths, err = inspectSQLWritePaths(sourceRoot, schemaPath)
	if err != nil {
		return SQLInventory{}, err
	}
	for _, path := range inventory.WritePaths {
		for _, target := range path.Tables {
			if !knownTables[target] && target != inventory.Ledger.Name {
				return SQLInventory{}, fmt.Errorf("%s: write path %s has no owner for %q", path.Source, path.Entry, target)
			}
		}
	}
	return inventory, nil
}

// Apply each rename to definitions already seen in the chain. A foreign key
// retains both its owning table and its target when either table is renamed.
func renameSQLTableObject(table string, clause []sqlToken, tables, alterations, indexes []sqlDefinition) error {
	if !slices.ContainsFunc(tables, func(d sqlDefinition) bool { return d.name == table }) {
		return fmt.Errorf("rename on unknown table %s", table)
	}
	if sqlIs(clause, 0, "rename", "constraint") {
		if len(clause) != 5 || !clause[2].name() || !clause[3].is("to") || !clause[4].name() {
			return fmt.Errorf("unsupported constraint rename on %s", table)
		}
		for _, group := range [][]sqlDefinition{tables, alterations} {
			for _, d := range group {
				if d.name != table {
					continue
				}
				for j := d.start; j+1 < len(d.tokens); j++ {
					if d.tokens[j].is("constraint") && d.tokens[j+1].value == clause[2].value {
						d.tokens[j+1].value = clause[4].value
						return nil
					}
				}
			}
		}
		return fmt.Errorf("rename of unknown constraint %s on %s", clause[2].value, table)
	}
	if len(clause) != 3 || !sqlIs(clause, 0, "rename", "to") || !clause[2].name() {
		return fmt.Errorf("unsupported rename on %s", table)
	}
	for _, group := range [][]sqlDefinition{tables, alterations, indexes} {
		for i := range group {
			d := &group[i]
			if d.name == table {
				d.name = sqlNamePart(clause[2])
			}
			for j := d.start; j < len(d.tokens); j++ {
				if d.tokens[j].is("references") {
					if target, end := sqlNameAt(d.tokens, j+1); SQLReadName(target) == table {
						d.tokens[end-1].value = clause[2].value
					}
				}
			}
		}
	}
	return nil
}

func triggerWhenCalls(tokens []sqlToken, known map[string]bool) []string {
	for i := range tokens {
		if sqlIs(tokens, i, "when", "(") {
			return sqlRoutineCalls(tokens[i+2:sqlGroupEnd(tokens, i+1)], known)
		}
	}
	return nil
}

func sqlStatementEnd(tokens []sqlToken, start int) int {
	atomicBlocks := 0
	for index := start; index < len(tokens); index++ {
		switch {
		case sqlIs(tokens, index, "begin", "atomic"):
			atomicBlocks++
		case atomicBlocks > 0 && sqlIs(tokens, index-1, ";", "end"):
			atomicBlocks--
		case atomicBlocks == 0 && sqlIs(tokens, index, ";"):
			return index
		}
	}
	return len(tokens)
}

func invertSQLGroups(groups map[string]string) (map[string]string, error) {
	inverted := make(map[string]string)
	for group, names := range groups {
		for _, name := range strings.Fields(names) {
			if inverted[name] != "" {
				return nil, fmt.Errorf("SQL policy has multiple classifications for %s", name)
			}
			inverted[name] = group
		}
	}
	return inverted, nil
}

func verifySQLPolicy(objects map[string]bool, policy map[string]string, kind string) error {
	for _, name := range sortedSQLNames(objects) {
		if policy[name] == "" {
			return fmt.Errorf("no SQL policy for %s %s", kind, name)
		}
	}
	for _, name := range sortedSQLNames(policy) {
		if !objects[name] {
			return fmt.Errorf("stale SQL policy for %s %s", kind, name)
		}
	}
	return nil
}

func sortedSQLNames[T any](index map[string]T) []string {
	values := make([]string, 0, len(index))
	for name := range index {
		values = append(values, name)
	}
	slices.Sort(values)
	return values
}

func sortedUnique(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}

func sqlFileAt(path string, line int) string {
	return fmt.Sprintf("%s:%d", path, line)
}

func sqlDefinitionHash(tokens []sqlToken) string {
	hash := sha256.New()
	for _, token := range tokens {
		fmt.Fprintf(hash, "%d:%d:%s", token.kind, len(token.value), token.value)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func sqlDisplay(tokens []sqlToken) string {
	values := make([]string, 0, len(tokens))
	for _, token := range tokens {
		values = append(values, token.value)
	}
	return strings.Join(values, " ")
}
