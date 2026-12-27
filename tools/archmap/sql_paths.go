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
	"strconv"
	"strings"
)

type SQLWritePath struct {
	Entry     string `yaml:"entry"`
	Function  string `yaml:"function,omitempty"`
	Operation string `yaml:"operation"`
	Table     string `yaml:"table"`
	Source    string `yaml:"source"`
}

var sqlMaintenanceEntries = map[string][]string{
	"SeedBuiltinHolidayCalendars":            {"migrate"},
	"ensureFixtureTenantAdmin":               {"seed-demo"},
	"CreateTenant":                           {"create-tenant"},
	"insertTenantTx":                         {"create-tenant"},
	"attachTenantOwnerTx":                    {"create-tenant"},
	"provisionTenantOwner":                   {"create-tenant"},
	"setManagedLogin":                        {"create-tenant"},
	"findOrCreateOperatorAccount":            {"create-tenant", "create-platform-admin"},
	"insertVerifiedAccountContact":           {"create-tenant", "create-platform-admin", "set-account-contact"},
	"issueOperatorPersonalSetup":             {"create-tenant", "create-platform-admin", "issue-password-setup"},
	"appendAccountPasswordAudit":             {"create-tenant", "create-platform-admin", "issue-password-setup"},
	"CreatePlatformAdmin":                    {"create-platform-admin"},
	"issuePasswordSetup":                     {"create-tenant", "create-platform-admin", "issue-password-setup"},
	"rebuildOrganizationDepartmentAncestors": {"organization-directory-write"},
	"removeRecordSearchDocuments":            {"search-reindex"},
	"upsertSearchDocuments":                  {"seed-demo", "search-reindex"},
}

var sqlMutationKeyword = regexp.MustCompile(`(?i)\b(?:insert\s+into|delete\s+from|update|truncate|merge\s+into|copy)\b`)
var ledgerChange = regexp.MustCompile(`(?i)\b(?:create|alter|drop)\s+table\s+(?:if\s+(?:not\s+)?exists\s+)?(?:only\s+)?(?:[\w"]+\.)?"?schema_migrations\b`)

// The inventory and the typed SQL gate enforce the same installer contract.
// Keep these assertions independent of the executor's implementation.
const (
	LedgerFile   = ActiveSchemaPath + "/migrate/ledger.go"
	LedgerDDL    = "CREATE TABLE schema_migrations ( name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now() )"
	LedgerInsert = "INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)"
)

func inspectSQLWritePaths(root string, routines map[string]bool) (SQLTable, []SQLWritePath, error) {
	const demoPath = ActiveSchemaPath + "/demo.sql"
	var ledger SQLTable
	var paths []SQLWritePath
	demo, err := os.ReadFile(filepath.Join(root, demoPath))
	if err != nil {
		return ledger, nil, err
	}
	tokens, err := tokenizeSQL(string(demo), 1)
	if err != nil {
		return ledger, nil, fmt.Errorf("%s: %w", demoPath, err)
	}
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		stmt := tokens[start:end]
		start = end + 1
		if len(stmt) == 0 {
			continue
		}
		writes := sqlWrites(stmt)
		if len(writes) != 1 || !stmt[0].is(writes[0].Operation) || len(sqlRoutineCalls(stmt, routines)) != 0 ||
			topLevelSQLKeyword(stmt, "conflict") {
			return ledger, nil, fmt.Errorf("%s: expected one direct demo write", sqlFileAt(demoPath, stmt[0].line))
		}
		write := writes[0]
		paths = append(paths, SQLWritePath{
			Entry: "seed-demo", Function: "SeedDemo", Operation: write.Operation,
			Table: write.Table, Source: sqlFileAt(demoPath, write.Line),
		})
	}

	// Include schema assets even when their package is not imported by a binary.
	err = filepath.WalkDir(filepath.Join(root, "internal", "data"), func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		items, found, err := inspectSQLGoFile(root, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		if found.Name != "" {
			if ledger.Name != "" {
				return fmt.Errorf("duplicate migration ledger at %s and %s", ledger.Source, found.Source)
			}
			ledger = found
		}
		paths = append(paths, items...)
		return nil
	})
	if err != nil {
		return ledger, nil, err
	}
	if ledger.Name == "" {
		return ledger, nil, fmt.Errorf("migration ledger not found under %s", ActiveSchemaPath)
	}
	return ledger, paths, nil
}

func inspectSQLGoFile(root, path string) ([]SQLWritePath, SQLTable, error) {
	var ledger SQLTable
	var paths []SQLWritePath
	lines := token.NewFileSet()
	file, err := parser.ParseFile(lines, filepath.Join(root, filepath.FromSlash(path)), nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, ledger, err
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	schema := dir == ActiveSchemaPath || strings.HasPrefix(dir, ActiveSchemaPath+"/")
	for _, declaration := range file.Decls {
		// Include helpers and package constants throughout the schema
		// tree. Asset packages may not hide writes outside Migrate.
		var node ast.Node
		var name string
		function, _ := declaration.(*ast.FuncDecl)
		if function != nil && function.Body != nil {
			name = function.Name.Name
			node = function.Body
		} else if group, ok := declaration.(*ast.GenDecl); schema && ok && (group.Tok == token.CONST || group.Tok == token.VAR) {
			node = group
		} else {
			continue
		}
		entries := sqlMaintenanceEntries[name]
		if schema && (dir != ActiveSchemaPath || len(entries) == 0) {
			entries = []string{"migrate"}
		}
		if len(entries) == 0 {
			continue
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
			if schema && ledgerChange.MatchString(text) {
				if path != LedgerFile || strings.Join(strings.Fields(text), " ") != LedgerDDL {
					scanErr = fmt.Errorf("%s:%d: only the ledger definition in %s is permitted", path, startLine, LedgerFile)
					return false
				}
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
				scanErr = fmt.Errorf("%s:%d: %w", path, startLine, err)
				return false
			}
			for _, write := range writes {
				source := sqlFileAt(path, startLine+write.Line-1)
				if write.Table == "" {
					scanErr = fmt.Errorf("%s: unresolved maintenance write in %s", source, name)
					return false
				}
				if schema && write.Operation == "insert" && SQLReadName(write.Table) == "schema_migrations" &&
					(path != LedgerFile || name != "install" || strings.Join(strings.Fields(text), " ") != LedgerInsert) {
					scanErr = fmt.Errorf("%s: unexpected migration ledger insert", source)
					return false
				}
				for _, entry := range entries {
					paths = append(paths, SQLWritePath{
						Entry: entry, Function: name, Operation: write.Operation,
						Table: strings.TrimPrefix(write.Table, "public."), Source: source,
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
