package archmap

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type SQLWritePath struct {
	Kind       string   `yaml:"kind"`
	Entry      string   `yaml:"entry"`
	Function   string   `yaml:"function,omitempty"`
	Operation  string   `yaml:"operation"`
	Tables     []string `yaml:"tables"`
	Source     string   `yaml:"source"`
	Resolution string   `yaml:"resolution,omitempty"`
}

var sqlMaintenanceEntries = map[string][]string{
	"Migrate":                                {"migrate"},
	"seedBuiltinHolidayCalendars":            {"migrate"},
	"SeedBuiltinHolidayCalendars":            {"migrate"},
	"ensureFixtureTenantAdmin":               {"seed-demo"},
	"CreateTenant":                           {"create-tenant"},
	"setPasswordLogin":                       {"create-tenant"},
	"insertTenantTx":                         {"create-tenant"},
	"attachTenantOwnerTx":                    {"create-tenant"},
	"provisionTenantOwner":                   {"create-tenant"},
	"setManagedLogin":                        {"create-tenant"},
	"findOrCreateOperatorAccount":            {"create-tenant", "create-platform-admin"},
	"insertVerifiedAccountContact":           {"create-tenant", "create-platform-admin", "set-account-contact"},
	"issueOperatorPersonalSetup":             {"create-tenant", "create-platform-admin", "issue-password-setup"},
	"appendAccountPasswordAudit":             {"create-tenant", "create-platform-admin", "issue-password-setup"},
	"CreatePlatformAdmin":                    {"create-platform-admin"},
	"issuePasswordSetup":                     {"create-tenant", "issue-password-setup"},
	"rebuildOrganizationDepartmentAncestors": {"organization-directory-write"},
	"removeRecordSearchDocuments":            {"search-reindex"},
	"upsertSearchDocuments":                  {"seed-demo", "search-reindex"},
}

var sqlMutationKeyword = regexp.MustCompile(`(?i)\b(?:insert\s+into|delete\s+from|update|truncate|merge\s+into|copy)\b`)
var ledgerChange = regexp.MustCompile(`(?i)\b(?:create|alter|drop)\s+table\s+(?:if\s+(?:not\s+)?exists\s+)?(?:only\s+)?(?:[\w"]+\.)?"?schema_migrations\b`)
var ledgerDDL = regexp.MustCompile(`(?i)^\s*create\s+table\s+(?:if\s+not\s+exists\s+)?schema_migrations\s*\(`)

func inspectSQLWritePaths(root, schemaPath string) (SQLTable, []SQLWritePath, error) {
	demoPath := schemaPath + "/demo.sql"
	var ledger SQLTable
	var paths []SQLWritePath
	demo, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(demoPath)))
	if err != nil {
		return ledger, nil, err
	}
	demoWrites, err := SQLWrites(string(demo))
	if err != nil {
		return ledger, nil, err
	}
	for _, write := range demoWrites {
		paths = append(paths, SQLWritePath{
			Kind: "maintenance", Entry: "seed-demo", Function: "SeedDemo", Operation: write.Operation,
			Tables: []string{write.Table}, Source: fmt.Sprintf("%s:%d", demoPath, write.Line),
		})
	}
	dirs := []string{schemaPath}
	if schemaPath == ActiveSchemaPath {
		dirs = append(dirs, schemaPath+"/migrate")
	}
	for _, dir := range dirs {
		files, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if dir != schemaPath && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return ledger, nil, err
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
				continue
			}
			path := dir + "/" + file.Name()
			items, foundLedger, err := inspectSQLGoFile(root, path, false)
			if err != nil {
				return ledger, nil, err
			}
			if foundLedger.Name != "" {
				if ledger.Name != "" {
					return ledger, nil, fmt.Errorf("duplicate migration ledger at %s and %s", ledger.Source, foundLedger.Source)
				}
				ledger = foundLedger
			}
			paths = append(paths, items...)
		}
	}
	if ledger.Name == "" {
		return ledger, nil, fmt.Errorf("migration ledger not found under %s", schemaPath)
	}
	// The frozen checkout predates the data layer. Its legacy packages and
	// schema must remain reproducible independently from the active inventory.
	roots := []string{filepath.Join(root, "internal", "domain"), filepath.Join(root, "internal", "eventkit")}
	if schemaPath == ActiveSchemaPath {
		roots = []string{filepath.Join(root, "internal", "data")}
	}
	for _, ownedRoot := range roots {
		if _, err := os.Stat(ownedRoot); err == nil {
			if err := filepath.WalkDir(ownedRoot, func(fullPath string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
					return walkErr
				}
				rel, err := filepath.Rel(root, fullPath)
				if err != nil {
					return err
				}
				// Only the two packages scanned for the ledger above are done.
				// Service asset packages need scanning even when no binary imports them.
				if slices.Contains(dirs, filepath.ToSlash(filepath.Dir(rel))) {
					return nil
				}
				items, _, err := inspectSQLGoFile(root, filepath.ToSlash(rel), true)
				if err != nil {
					return err
				}
				paths = append(paths, items...)
				return nil
			}); err != nil {
				return ledger, nil, err
			}
		} else if !os.IsNotExist(err) {
			return ledger, nil, err
		}
	}
	return ledger, paths, nil
}

func inspectSQLGoFile(root, path string, maintenanceOnly bool) ([]SQLWritePath, SQLTable, error) {
	var ledger SQLTable
	var paths []SQLWritePath
	lines := token.NewFileSet()
	file, err := parser.ParseFile(lines, filepath.Join(root, filepath.FromSlash(path)), nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, ledger, err
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	executor := dir == ActiveSchemaPath+"/migrate"
	activeSchema := dir == ActiveSchemaPath || strings.HasPrefix(dir, ActiveSchemaPath+"/")
	for _, declaration := range file.Decls {
		// Include helpers and package constants throughout the active schema
		// tree. Asset packages may not hide writes outside Migrate.
		var node ast.Node
		var name string
		function, _ := declaration.(*ast.FuncDecl)
		if function != nil && function.Body != nil {
			name = function.Name.Name
			node = function.Body
		} else if group, ok := declaration.(*ast.GenDecl); activeSchema && ok && (group.Tok == token.CONST || group.Tok == token.VAR) {
			node = group
		} else {
			continue
		}
		entries := sqlMaintenanceEntries[name]
		if path == FrozenSchemaPath+"/event_projection_rebuild.go" && name == "RebuildBrokerProjection" {
			entries = []string{"rebuild-event-projection"}
		}
		if activeSchema && (dir != ActiveSchemaPath || len(entries) == 0) {
			entries = []string{"migrate"}
		}
		if name == "issuePasswordSetup" && path == "internal/data/identity/password_setups.go" {
			entries = slices.Concat(entries, []string{"create-platform-admin"})
		}
		if maintenanceOnly && len(entries) == 0 {
			continue
		}
		var mappingLiterals map[token.Pos]bool
		if function != nil {
			mappingLiterals = sqlGoMappingLiterals(function)
		}
		var scanErr error
		ast.Inspect(node, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if scanErr != nil || !ok || literal.Kind != token.STRING {
				return scanErr == nil
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				scanErr = err
				return false
			}
			startLine := lines.Position(literal.Pos()).Line
			if activeSchema && !executor && ledgerChange.MatchString(text) {
				scanErr = fmt.Errorf("%s:%d: only schema/migrate can define or change the migration ledger", path, startLine)
				return false
			}
			if !activeSchema && name == "Migrate" && strings.Contains(text, "CREATE TABLE IF NOT EXISTS schema_migrations") ||
				executor && ledgerDDL.MatchString(text) {
				if ledger.Name != "" {
					scanErr = fmt.Errorf("%s:%d: duplicate migration ledger already at %s", path, startLine, ledger.Source)
					return false
				}
				ledger = SQLTable{Name: "schema_migrations", Owner: "platform", Source: fmt.Sprintf("%s:%d", path, startLine)}
			}
			if !sqlMutationKeyword.MatchString(text) || text == "update" || text == "UPDATE" {
				return true
			}
			writes, err := SQLWrites(text)
			if err != nil {
				// Only statement starts and known maintenance commands are inspected.
				// Other fragments can be half of a larger SQL expression.
				if len(entries) != 0 || startsSQLWrite(text) {
					scanErr = fmt.Errorf("%s:%d: %w", path, startLine, err)
				}
				return scanErr == nil
			}
			for _, write := range writes {
				source := fmt.Sprintf("%s:%d", path, startLine+write.Line-1)
				if write.Table == "" {
					var targets []string
					if mappingLiterals[literal.Pos()] {
						targets = sqlGoDynamicTables(function, path, name)
					}
					if len(targets) == 0 {
						scanErr = fmt.Errorf("%s: unresolved dynamic Go write in %s", source, name)
						return false
					}
					paths = append(paths, SQLWritePath{
						Kind: "dynamic-go", Entry: name, Function: name, Operation: write.Operation,
						Tables: targets, Source: source, Resolution: "mapping.table comes from the literal range in commitPlanningTeam",
					})
					continue
				}
				for _, entry := range entries {
					paths = append(paths, SQLWritePath{
						Kind: "maintenance", Entry: entry, Function: name, Operation: write.Operation,
						Tables: []string{SQLReadName(write.Table)}, Source: source,
					})
				}
			}
			return true
		})
		if scanErr != nil {
			return nil, ledger, scanErr
		}
	}
	return paths, ledger, nil
}

func startsSQLWrite(source string) bool {
	source = strings.TrimSpace(strings.ToLower(source))
	return strings.HasPrefix(source, "insert into") || strings.HasPrefix(source, "delete from") ||
		strings.HasPrefix(source, "update ") || strings.HasPrefix(source, "truncate ") ||
		strings.HasPrefix(source, "merge into") || strings.HasPrefix(source, "copy ")
}

func sqlGoDynamicTables(function *ast.FuncDecl, path, name string) []string {
	if path != "internal/store/planning_teams.go" || name != "commitPlanningTeam" {
		return nil
	}
	var tables []string
	for _, statement := range function.Body.List {
		loop, ok := statement.(*ast.RangeStmt)
		if !ok {
			continue
		}
		mapping, ok := loop.Value.(*ast.Ident)
		if !ok || mapping.Name != "mapping" {
			continue
		}
		items, ok := loop.X.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		for _, expression := range items.Elts {
			item, ok := expression.(*ast.CompositeLit)
			if !ok || len(item.Elts) == 0 {
				return nil
			}
			name, ok := item.Elts[0].(*ast.BasicLit)
			if !ok || name.Kind != token.STRING {
				return nil
			}
			table, err := strconv.Unquote(name.Value)
			if err != nil || table == "" {
				return nil
			}
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	return tables
}

func sqlGoMappingLiterals(function *ast.FuncDecl) map[token.Pos]bool {
	if function.Name.Name != "commitPlanningTeam" {
		return nil
	}
	literals := make(map[token.Pos]bool)
	ast.Inspect(function.Body, func(node ast.Node) bool {
		binary, ok := node.(*ast.BinaryExpr)
		if !ok || binary.Op != token.ADD {
			return true
		}
		left, literal := binary.X.(*ast.BasicLit)
		right, selector := binary.Y.(*ast.SelectorExpr)
		if literal && selector && right.Sel.Name == "table" {
			if id, ok := right.X.(*ast.Ident); ok && id.Name == "mapping" {
				literals[left.Pos()] = true
			}
		}
		return true
	})
	return literals
}
