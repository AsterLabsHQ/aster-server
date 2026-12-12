package archguard

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"

	"ones.local/backend/internal/tools/archmap"
)

func checkTargetGrants(contracts map[packagePair]string, used map[packagePair]bool) error {
	for pair, owner := range contracts {
		from, ok := classifyTarget(pair.source)
		to, known := classifyTarget(pair.target)
		if !ok || !known || to.role != "contract" || from.owner == to.owner || strings.TrimSpace(owner) == "" || !used[pair] {
			return fmt.Errorf("invalid or unused contract grant %s -> %s", pair.source, pair.target)
		}
	}
	return nil
}

// The target checks are deliberately separate from the active legacy policy.
// Apply them per file so external tests cannot lend imports to production.
func checkTargetFile(root, module, source, kind string, pkg *packages.Package, file *ast.File,
	registry writeRegistry, contracts map[packagePair]string, used map[packagePair]bool,
) error {
	policy, ok := classifyTarget(source)
	if !ok {
		return fmt.Errorf("unclassified target package %s", source)
	}
	name := policy.name
	if name != "" && kind == externalTestImport {
		name += "_test"
	}
	if name != "" && file.Name.Name != name {
		return fmt.Errorf("expected package %s, got %s", name, file.Name.Name)
	}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		if local, ok := strings.CutPrefix(imported, module+"/"); ok {
			pair := packagePair{source, local}
			if !targetAllows(pair, kind, contracts) {
				return fmt.Errorf("%s may not import %s", source, local)
			}
			if kind == productionImport {
				used[pair] = true
			}
		} else if !targetExternalImport(policy.role, imported, kind) {
			return fmt.Errorf("%s may not import %s", source, imported)
		}
	}
	unit := ManagedPackage{ImportPath: pkg.PkgPath, SQLMode: SQLForbidden, Owner: policy.owner}
	if policy.role == "tool" || policy.role == "fixture" {
		unit.SQLMode = SQLUnmanaged
	}
	switch policy.sql {
	case readSQL, lockSQL, transactionSQL:
		unit.SQLMode = SQLReadOnly
	case ownedSQL, maintenanceSQL:
		unit.SQLMode = SQLOwned
		// These packages share the inventory owner "platform", but they
		// cannot share grants for writes, including indirect routine writes.
		if policy.role == "platform" {
			registry.owners = maps.Clone(registry.owners)
			for table, owner := range registry.owners {
				if owner == "platform" && platformWriter[table] != source {
					delete(registry.owners, table)
				}
			}
		}
	}
	visit := func(node ast.Node, stack []ast.Node, statement *resolvedSQL) error {
		if statement != nil {
			return checkTargetStatement(policy.sql, statement.text)
		}
		if kind == productionImport && policy.role == "contract" {
			if err := checkContractNode(pkg.TypesInfo, node, stack); err != nil {
				return err
			}
		}
		if kind == productionImport && policy.role != "access/predicate" {
			if expr, ok := node.(ast.Expr); ok && publishesSQL(pkg.TypesInfo, expr, stack, policy) {
				return fmt.Errorf("%s publishes SQL or a shared predicate outside access/predicate", policy.role)
			}
		}
		switch n := node.(type) {
		case *ast.FuncDecl:
			if n.Name.Name == "init" && (policy.role == "http" || policy.role == "api" || policy.role == "wiring") {
				return errors.New("implicit route registration through init")
			}
		case *ast.Ident:
			obj := pkg.TypesInfo.Uses[n]
			if obj == nil || obj.Pkg() == nil {
				return nil
			}
			if policy.role == "http" {
				imported := strings.TrimPrefix(obj.Pkg().Path(), module+"/")
				if target, ok := classifyTarget(imported); ok && target.role == "domain" {
					switch obj := obj.(type) {
					case *types.TypeName, *types.Const:
					case *types.Var:
						if !obj.IsField() {
							return errors.New("HTTP may only consume domain values")
						}
					default:
						return errors.New("HTTP may only consume domain values")
					}
				}
			}
			if fn, ok := obj.(*types.Func); ok {
				if fn.Pkg().Path() == "net/http" && policy.role != "api" && (fn.Name() == "Handle" || fn.Name() == "HandleFunc") {
					return errors.New("route registration outside the HTTP installer")
				}
			}
		}
		return nil
	}
	return errors.Join(checkSQLFile(root, pkg, file, unit, registry, visit)...)
}

// A contract may pass *sql.Tx to a port but cannot own transactions, publish
// SQL, or store the pool or a transaction in a DTO.
func checkContractNode(info *types.Info, node ast.Node, stack []ast.Node) error {
	switch n := node.(type) {
	case *ast.GenDecl:
		if n.Tok == token.VAR && len(stack) == 1 {
			return errors.New("mutable contract global")
		}
	case *ast.Ident:
		obj := info.Uses[n]
		if obj == nil || obj.Pkg() == nil {
			return nil
		}
		if obj.Pkg().Path() == "database/sql" && !isTxParameter(n, stack) {
			return errors.New("contract may reference database/sql only in *sql.Tx parameters")
		}
		if obj.Pkg().Path() == "context" && obj.Name() == "WithValue" {
			return errors.New("contract context injection")
		}
	}
	return nil
}

// A contract cannot contain SQL. Elsewhere, private execution statements
// stay with their owner. Only access/predicate can export a SQL fragment.
func publishesSQL(info *types.Info, expr ast.Expr, stack []ast.Node, policy targetPackage) bool {
	text, ok := constantSQLString(info, expr)
	if !ok {
		// Use the static pieces surrounding a dynamic operand. go/types
		// already folds constant concatenations and imported constants.
		add, ok := expr.(*ast.BinaryExpr)
		if !ok || add.Op != token.ADD {
			return false
		}
		left, _ := constantSQLString(info, add.X)
		right, _ := constantSQLString(info, add.Y)
		if left == "" && right == "" {
			return false
		}
		text = left + "dynamic_arg" + right
	}
	if policy.role == "contract" {
		return archmap.IsSQLFragment(text)
	}
	for i, n := range stack {
		switch n := n.(type) {
		case *ast.ValueSpec:
			if i == 2 {
				for _, name := range n.Names {
					if name.IsExported() {
						return archmap.IsSQLFragment(text)
					}
				}
			}
		case *ast.ReturnStmt:
			if fn, ok := stack[1].(*ast.FuncDecl); ok && fn.Name.IsExported() {
				for _, result := range n.Results {
					if ast.Unparen(result) == expr {
						return archmap.IsSQLFragment(text)
					}
				}
			}
		}
	}
	return false
}

func isTxParameter(id *ast.Ident, stack []ast.Node) bool {
	if id.Name != "Tx" || len(stack) < 5 {
		return false
	}
	// Ident is the final selector of the parameter type. A result, embedded
	// field or a callback's DTO is not itself a parameter.
	for i := len(stack) - 1; i >= 2; i-- {
		field, ok := stack[i].(*ast.Field)
		if !ok {
			continue
		}
		fn, ok := stack[i-2].(*ast.FuncType)
		if !ok || fn.Params != stack[i-1] {
			return false
		}
		star, ok := ast.Unparen(field.Type).(*ast.StarExpr)
		if !ok {
			return false
		}
		sel, ok := ast.Unparen(star.X).(*ast.SelectorExpr)
		return ok && sel.Sel == id
	}
	return false
}

func checkTargetStatement(mode targetSQL, text string) error {
	switch mode {
	case readSQL, lockSQL:
		return archmap.CheckProjectionSQL(text, mode == lockSQL)
	case transactionSQL:
		switch strings.Join(strings.Fields(text), " ") {
		case "SAVEPOINT ones_tx_savepoint", "ROLLBACK TO SAVEPOINT ones_tx_savepoint", "RELEASE SAVEPOINT ones_tx_savepoint":
			return nil
		}
		return errors.New("platform/db is limited to transaction control")
	}
	return nil
}

var platformWriter = map[string]string{
	"background_job_leases": "internal/platform/jobs",
	"job_delivery_scopes":   "internal/platform/jobs",
	"file_objects":          "internal/platform/files",
	"file_quotas":           "internal/platform/files",
	"file_uploads":          "internal/platform/files",
	"media_runs":            "internal/platform/media",
	"media_staging":         "internal/platform/media",
	"schema_migrations":     "internal/platform/schema",
}

func targetExternalImport(role, imported, kind string) bool {
	if kind != productionImport && imported == "testing" {
		return true
	}
	switch role {
	case "artifact":
		return imported == "embed"
	case "contract":
		if imported == "context" || imported == "database/sql" {
			return true
		}
		fallthrough
	case "kernel", "domain":
		switch imported {
		case "bytes", "cmp", "errors", "maps", "math", "slices", "sort", "strconv", "strings", "unicode", "unicode/utf8":
			return true
		}
		return false
	}
	return true
}
