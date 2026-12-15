package archguard

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

const schemaImport = "github.com/AsterLabsHQ/aster-server/" + archmap.ActiveSchemaPath

// The inventory verifies the fixed SQL assets and the exact bootstrap write.
// Only the embedded statements and the schema-qualified readiness view require
// special handling at their typed execution sites.
func approvedSchemaSQL(root string, pkg *packages.Package, file *ast.File, expressions sqlExpressions,
	call *ast.CallExpr, selector *ast.SelectorExpr, unit ManagedPackage, sink sqlSink,
) bool {
	// The only raw-driver access is an unconditional discard. The callback
	// cannot use the underlying handle or execute any other expression.
	if pkg.PkgPath == schemaImport+"/migrate" && unit.SQLMode == SQLOwned && unit.Owner == "platform" &&
		sink.kind == opaqueSQLSink && selector.Sel.Name == "Raw" && len(call.Args) == 1 {
		return discardsSession(pkg.TypesInfo, call.Args[0])
	}
	if (pkg.PkgPath != schemaImport && pkg.PkgPath != schemaImport+"/migrate") || unit.SQLMode != SQLOwned || unit.Owner != "platform" ||
		sink.kind != sqlTextSink || sink.argument != 1 || len(call.Args) < 2 {
		return false
	}
	path, err := filepath.Rel(root, pkg.Fset.Position(call.Pos()).Filename)
	if err != nil {
		return false
	}
	var function string
	for _, declaration := range file.Decls {
		if current, ok := declaration.(*ast.FuncDecl); ok && current.Recv == nil &&
			current.Pos() < call.Pos() && current.End() > call.End() {
			function = current.Name.Name
			break
		}
	}
	statement := ast.Unparen(call.Args[1])
	if pkg.PkgPath == schemaImport+"/migrate" {
		// Moving the executor must not turn its package into a blanket DDL
		// exemption. Only the registered ledger definition can bootstrap it.
		const ledger = `CREATE TABLE IF NOT EXISTS schema_migrations (
			version bigint PRIMARY KEY CHECK (version > 0),
			name text NOT NULL UNIQUE CHECK (name ~ '^[0-9]{4}_[a-z0-9_]+\.sql$'),
			checksum text NOT NULL,
			min_compatible_version bigint NOT NULL DEFAULT 0 CHECK (min_compatible_version >= 0 AND min_compatible_version <= version),
			state text NOT NULL DEFAULT 'applied' CHECK (state IN ('applying', 'applied')),
			target_oid oid,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`
		const upgrade = `ALTER TABLE schema_migrations
    DROP CONSTRAINT schema_migrations_pkey;
ALTER TABLE schema_migrations
    ADD COLUMN version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    ADD PRIMARY KEY (version),
    ADD UNIQUE (name),
    ADD CHECK (name ~ '^[0-9]{4}_[a-z0-9_]+\.sql$'),
    ADD COLUMN min_compatible_version bigint NOT NULL DEFAULT 0 CHECK (min_compatible_version >= 0 AND min_compatible_version <= version),
    ADD COLUMN state text NOT NULL DEFAULT 'applied' CHECK (state IN ('applying', 'applied')),
    ADD COLUMN target_oid oid;
ALTER TABLE schema_migrations ALTER COLUMN version DROP DEFAULT`

		if selector.Sel.Name != "ExecContext" || len(call.Args) != 2 {
			return false
		}
		if matchesSchemaSQL(pkg.TypesInfo, statement, strings.Join(strings.Fields(ledger), " ")) ||
			matchesSchemaSQL(pkg.TypesInfo, statement, strings.Join(strings.Fields(upgrade), " ")) {
			return true
		}
		// Only the private, embedded step and the narrow concurrent-index
		// builder may reach nonconstant SQL sinks.
		switch filepath.ToSlash(path) {
		case archmap.ActiveSchemaPath + "/migrate/executor.go":
			field, ok := statement.(*ast.SelectorExpr)
			return function == "executeFile" && ok && field.Sel.Name == "sql" && qualifiedType(pkg.TypesInfo.TypeOf(field.X)) == schemaImport+"/migrate.step"
		case archmap.ActiveSchemaPath + "/migrate/index.go":
			expr, ok := statement.(*ast.CallExpr)
			if !ok || function != "execIndex" {
				return false
			}
			method, ok := expr.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "statement" {
				return false
			}
			ptr, ok := pkg.TypesInfo.TypeOf(method.X).(*types.Pointer)
			return ok && qualifiedType(ptr.Elem()) == schemaImport+"/migrate.indexOperation"
		}
		return false
	}
	switch filepath.ToSlash(path) {
	case archmap.ActiveSchemaPath + "/migrate.go":
		if selector.Sel.Name != "ExecContext" {
			return false
		}
		switch function {
		case "installServices":
			return len(call.Args) == 2 && embeddedSchemaAsset(pkg, file, statement, "serviceGrantsSQL", "service_grants.sql")
		case "initializeViews":
			return len(call.Args) == 2 && (embeddedSchemaAsset(pkg, file, statement, "runtimeStatusSQL", "runtime_status.sql") ||
				matchesSchemaSQL(pkg.TypesInfo, statement, "CREATE VIEW runtime_service_grants_desired AS SELECT * FROM runtime_active_grants"))
		case "installViews":
			if len(call.Args) != 2 {
				return false
			}
			if embeddedSchemaAsset(pkg, file, statement, "runtimeStatusSQL", "runtime_status.sql") {
				return true
			}
			replace, ok := statement.(*ast.CallExpr)
			if !ok || len(replace.Args) != 4 {
				return false
			}
			fn, ok := replace.Fun.(*ast.SelectorExpr)
			if !ok || fn.Sel.Name != "Replace" || pkg.TypesInfo.Uses[fn.Sel].Pkg().Path() != "strings" {
				return false
			}
			return embeddedSchemaAsset(pkg, file, replace.Args[0], "desiredSQL", "desired.sql") &&
				matchesSchemaSQL(pkg.TypesInfo, replace.Args[1], "$versions$"+"{}"+"$versions$") &&
				approvedGrantPayload(pkg.TypesInfo, replace.Args[2], replace.Args[3])
		case "seedDemo":
			return len(call.Args) == 2 && embeddedSchemaAsset(pkg, file, statement, "demoSQL", "demo.sql")
		case "ensureFixtureTenantAdmin":
			const insert = "INSERT INTO tenant_admins (tenant_id, member_id, role) SELECT tenant_id, id, 'owner' FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3 AND disabled_at IS NULL ON CONFLICT DO NOTHING"
			return len(call.Args) == 5 && matchesSchemaSQL(pkg.TypesInfo, statement, insert)
		}
	case archmap.ActiveSchemaPath + "/runtime_schema.go":
		const login = "SELECT pg_catalog.current_schema(), CURRENT_USER, (SELECT pg_catalog.pg_get_userbyid(c.relowner) = CURRENT_USER " +
			"FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace " +
			"WHERE n.nspname = pg_catalog.current_schema() AND c.relname = 'schema_migrations' AND c.relkind = 'r')"
		return function == "checkRuntimeSnapshot" && selector.Sel.Name == "QueryRowContext" &&
			(len(call.Args) == 2 && matchesSchemaSQL(pkg.TypesInfo, statement, login) ||
				qualifiedRuntimeSchemaQuery(expressions, statement, len(call.Args)))
	}
	return false
}

func matchesSchemaSQL(info *types.Info, expression ast.Expr, expected string) bool {
	sql, ok := constantSQLString(info, expression)
	return ok && strings.Join(strings.Fields(sql), " ") == expected
}

func embeddedSchemaAsset(pkg *packages.Package, file *ast.File, expression ast.Expr, name, asset string) bool {
	identifier, ok := expression.(*ast.Ident)
	if !ok || identifier.Name != name {
		return false
	}
	variable, ok := pkg.TypesInfo.Uses[identifier].(*types.Var)
	if !ok || variable != pkg.Types.Scope().Lookup(name) {
		return false
	}
	for _, declaration := range file.Decls {
		group, ok := declaration.(*ast.GenDecl)
		if !ok || group.Tok != token.VAR || len(group.Specs) != 1 || group.Doc == nil {
			continue
		}
		spec := group.Specs[0].(*ast.ValueSpec)
		if len(spec.Names) != 1 || len(spec.Values) != 0 || pkg.TypesInfo.Defs[spec.Names[0]] != variable {
			continue
		}
		for _, comment := range group.Doc.List {
			if comment.Text == "//go:embed "+asset {
				return !assignedOrEscaped(pkg, variable)
			}
		}
	}
	return false
}

func assignedOrEscaped(pkg *packages.Package, variable *types.Var) bool {
	var unsafe bool
	for _, file := range pkg.Syntax {
		ast.Inspect(file, func(node ast.Node) bool {
			if unsafe {
				return false
			}
			switch node := node.(type) {
			case *ast.AssignStmt:
				for _, lhs := range node.Lhs {
					unsafe = unsafe || schemaAssetVariable(pkg.TypesInfo, lhs, variable)
				}
			case *ast.RangeStmt:
				unsafe = schemaAssetVariable(pkg.TypesInfo, node.Key, variable) || schemaAssetVariable(pkg.TypesInfo, node.Value, variable)
			case *ast.UnaryExpr:
				unsafe = node.Op == token.AND && schemaAssetVariable(pkg.TypesInfo, node.X, variable)
			}
			return !unsafe
		})
	}
	return unsafe
}

func schemaAssetVariable(info *types.Info, expression ast.Expr, variable *types.Var) bool {
	if expression == nil {
		return false
	}
	identifier, ok := ast.Unparen(expression).(*ast.Ident)
	return ok && info.Uses[identifier] == variable
}

func qualifiedRuntimeSchemaQuery(expressions sqlExpressions, expression ast.Expr, argc int) bool {
	query, ok := expression.(*ast.BinaryExpr)
	if !ok || query.Op != token.ADD {
		return false
	}
	const prefix = "SELECT pg_catalog.to_jsonb(runtime_schema_status) FROM"
	if argc != 2 || !matchesSchemaSQL(expressions.info, query.X, prefix) {
		return false
	}
	view, ok := ast.Unparen(query.Y).(*ast.Ident)
	if !ok {
		return false
	}
	variable, ok := expressions.info.Uses[view].(*types.Var)
	if !ok {
		return false
	}
	sanitize, ok := expressions.values[variable].(*ast.CallExpr)
	if !ok || len(sanitize.Args) != 0 {
		return false
	}
	method, ok := ast.Unparen(sanitize.Fun).(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Sanitize" {
		return false
	}
	identifier, ok := ast.Unparen(method.X).(*ast.CompositeLit)
	if !ok || qualifiedType(expressions.info.TypeOf(identifier)) != pgxImport+".Identifier" || len(identifier.Elts) != 2 {
		return false
	}
	name, ok := constantSQLString(expressions.info, identifier.Elts[1])
	return ok && name == "runtime_schema_status"
}

func discardsSession(info *types.Info, expr ast.Expr) bool {
	fn, ok := expr.(*ast.FuncLit)
	if !ok || len(fn.Body.List) != 1 {
		return false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	selector, ok := ret.Results[0].(*ast.SelectorExpr)
	if !ok {
		return false
	}
	obj := info.Uses[selector.Sel]
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "database/sql/driver" && obj.Name() == "ErrBadConn" && info.Selections[selector] == nil
}

func approvedGrantPayload(info *types.Info, replacement, count ast.Expr) bool {
	one, ok := count.(*ast.BasicLit)
	if !ok || one.Value != "1" {
		return false
	}
	end, ok := replacement.(*ast.BinaryExpr)
	if !ok || end.Op != token.ADD || !matchesSchemaSQL(info, end.Y, "$versions$") {
		return false
	}
	start, ok := end.X.(*ast.BinaryExpr)
	if !ok || start.Op != token.ADD || !matchesSchemaSQL(info, start.X, "$versions$") {
		return false
	}
	payload, ok := start.Y.(*ast.CallExpr)
	if !ok || len(payload.Args) != 1 {
		return false
	}
	return qualifiedType(info.TypeOf(payload.Args[0])) == schemaImport+".grantJSON" && types.Identical(info.TypeOf(payload), types.Typ[types.String]) && info.Types[payload.Fun].IsType()
}
