package archguard

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"

	"ones.local/backend/internal/archmap"
)

const schemaImport = "ones.local/backend/" + archmap.ActiveSchemaPath

// The inventory verifies the fixed SQL assets and the exact bootstrap write.
// Only embedded statements, verified legacy body evacuation, and the
// schema-qualified readiness view require special handling at their typed sites.
func approvedSchemaSQL(root string, pkg *packages.Package, file *ast.File, expressions sqlExpressions,
	call *ast.CallExpr, selector *ast.SelectorExpr, unit ManagedPackage, sink sqlSink,
) bool {
	if pkg.PkgPath != schemaImport || unit.SQLMode != SQLOwned || unit.Owner != "platform" ||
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
	switch filepath.ToSlash(path) {
	case archmap.ActiveSchemaPath + "/migrate.go":
		if selector.Sel.Name != "ExecContext" {
			return false
		}
		switch function {
		case "migrate":
			const ledger = "CREATE TABLE IF NOT EXISTS schema_migrations ( name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now() )"
			return len(call.Args) == 2 && (matchesSchemaSQL(pkg.TypesInfo, statement, ledger) ||
				embeddedSchemaAsset(pkg, file, statement, "baselineSQL", "migrations/0001_baseline.sql") ||
				embeddedSchemaAsset(pkg, file, statement, "eventStreamSQL", "migrations/0002_event_stream.sql") ||
				embeddedSchemaAsset(pkg, file, statement, "jobsRuntimeSQL", "migrations/0003_jobs_runtime.sql") ||
				embeddedSchemaAsset(pkg, file, statement, "attachmentMetadataSQL", "migrations/0004_attachment_metadata.sql") ||
				embeddedSchemaAsset(pkg, file, statement, "attachmentBodyRetireSQL", "migrations/0005_attachment_filestore.sql"))
		case "SeedDemo":
			return len(call.Args) == 2 && embeddedSchemaAsset(pkg, file, statement, "demoSQL", "demo.sql")
		case "ensureFixtureTenantAdmin":
			const insert = "INSERT INTO tenant_admins (tenant_id, member_id) SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3 AND disabled_at IS NULL ON CONFLICT DO NOTHING"
			return len(call.Args) == 5 && matchesSchemaSQL(pkg.TypesInfo, statement, insert)
		}
	case archmap.ActiveSchemaPath + "/legacy_attachments.go":
		if function != "evacuateAttachmentBodies" || selector.Sel.Name != "ExecContext" {
			return false
		}
		const lock = "LOCK TABLE project_attachments IN ACCESS EXCLUSIVE MODE"
		const record = "UPDATE project_attachments SET external_file_id = $4, content_type = $5, upload_expires_at = expires_at, confirmed_at = uploaded_at, recycle_at = CASE WHEN record_id IS NULL THEN expires_at END WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND external_file_id IS NULL"
		return len(call.Args) == 2 && matchesSchemaSQL(pkg.TypesInfo, statement, lock) ||
			len(call.Args) == 7 && matchesSchemaSQL(pkg.TypesInfo, statement, record)
	case archmap.ActiveSchemaPath + "/runtime_schema.go":
		return function == "CheckRuntimeSchema" && selector.Sel.Name == "QueryRowContext" &&
			len(call.Args) == 3 && qualifiedRuntimeSchemaQuery(expressions, statement)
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

func qualifiedRuntimeSchemaQuery(expressions sqlExpressions, expression ast.Expr) bool {
	query, ok := expression.(*ast.BinaryExpr)
	if !ok || query.Op != token.ADD {
		return false
	}
	const prefix = "SELECT COALESCE($1::text[] <@ migrations, false), COALESCE(privileges_ready, false) FROM"
	if !matchesSchemaSQL(expressions.info, query.X, prefix) {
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
