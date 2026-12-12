package archguard

import (
	"fmt"
	"go/ast"
	"go/types"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Only platform/db owns transaction boundaries. Resolve the physical source
// path once per file so //line directives cannot change the policy or key.
type transactionScope struct {
	file, owner string
	allowed     bool
	scan        *sqlScan
	info        *types.Info
}

func (scan *sqlScan) transactions(root string, pkg *packages.Package, file *ast.File, unit ManagedPackage) (transactionScope, error) {
	filename, err := filepath.Rel(root, pkg.Fset.PositionFor(file.Pos(), false).Filename)
	if err != nil {
		return transactionScope{}, err
	}
	filePath := filepath.ToSlash(filename)
	scope := transactionScope{
		file: filePath, owner: unit.Owner, scan: scan, info: pkg.TypesInfo,
		allowed: path.Dir(filePath) == "internal/platform/db",
	}
	if rest, ok := strings.CutPrefix(scope.file, "internal/app/query/"); ok {
		scope.owner, _, _ = strings.Cut(rest, "/")
	}
	return scope, nil
}

func (scope transactionScope) check(node ast.Node, stack []ast.Node) error {
	if scope.allowed {
		return nil
	}
	switch n := node.(type) {
	case *ast.InterfaceType:
		return checkTransactionInterface(scope.info.TypeOf(n))
	case *ast.TypeSpec:
		return scope.checkNamedInterface(n.Name, n.Type)
	case *ast.Field:
		// A type parameter can refer to a named constraint (e.g. pgx.Tx).
		// Check the constraint once even when several parameters share it.
		if len(n.Names) > 0 {
			return scope.checkNamedInterface(n.Names[0], n.Type)
		}
	case *ast.Ident:
		fn, ok := scope.info.Uses[n].(*types.Func)
		if !ok || !transactionFunction(fn) {
			return nil
		}
		if !directTransactionCall(n, stack) {
			return fmt.Errorf("opaque transaction method value %s outside platform/db", fn.Name())
		}
		return scope.record(stack, fn.Name())
	}
	return nil
}

// Explicit interface literals are checked at their own node. A declaration
// or alias that refers to another interface has no such node in this file.
func (scope transactionScope) checkNamedInterface(name *ast.Ident, expr ast.Expr) error {
	obj, ok := scope.info.Defs[name].(*types.TypeName)
	if _, explicit := ast.Unparen(expr).(*ast.InterfaceType); !ok || explicit {
		return nil
	}
	return checkTransactionInterface(obj.Type())
}

func (scope transactionScope) record(stack []ast.Node, operation string) error {
	if scope.allowed {
		return nil
	}
	if !scope.scan.collectTransactions {
		return fmt.Errorf("transaction control %s outside platform/db", operation)
	}
	key := sqlDebtKey(scope.file, scope.scan.sqlFunction(scope.info, stack), scope.owner, "transaction:"+operation)
	scope.scan.sites = append(scope.scan.sites, key)
	return nil
}

func directTransactionCall(id *ast.Ident, stack []ast.Node) bool {
	var expr ast.Expr = id
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.SelectorExpr:
			if n.Sel != id {
				return false
			}
			expr = n
		case *ast.ParenExpr:
			expr = n
		case *ast.CallExpr:
			return n.Fun == expr
		default:
			return false
		}
	}
	return false
}

func transactionFunction(fn *types.Func) bool {
	if fn.Pkg() == nil {
		return false
	}
	name := fn.Name()
	if name != "Commit" && name != "Rollback" && !strings.HasPrefix(name, "Begin") {
		return false
	}
	pkg := fn.Pkg().Path()
	if packageBelow(pkg, "database/sql") || packageBelow(pkg, pgxImport) || strings.HasSuffix(pkg, "/internal/platform/db") {
		return true
	}
	// Narrow ports can expose a database method without naming its driver.
	sig := fn.Signature()
	if sig.Recv() == nil {
		return false
	}
	if _, ok := sig.Recv().Type().Underlying().(*types.Interface); !ok {
		return false
	}
	if strings.HasPrefix(name, "Begin") && sig.Results().Len() > 0 {
		switch qualifiedType(sig.Results().At(0).Type()) {
		case "database/sql.Tx", "database/sql/driver.Tx", pgxImport + ".Tx":
			return true
		}
	}
	return transactionEnd(fn)
}

func checkTransactionInterface(typ types.Type) error {
	iface, ok := typ.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	for i := 0; i < iface.NumMethods(); i++ {
		if transactionEnd(iface.Method(i)) {
			return fmt.Errorf("transaction interface %s outside platform/db", iface.Method(i).Name())
		}
	}
	return nil
}

func transactionEnd(fn *types.Func) bool {
	if fn.Name() != "Commit" && fn.Name() != "Rollback" {
		return false
	}
	sig := fn.Signature()
	if sig.Results().Len() != 1 || !types.Identical(sig.Results().At(0).Type(), types.Universe.Lookup("error").Type()) {
		return false
	}
	if sig.Params().Len() == 0 {
		return true
	}
	if sig.Params().Len() != 1 {
		return false
	}
	ctx, ok := types.Unalias(sig.Params().At(0).Type()).(*types.Named)
	return ok && qualifiedType(ctx) == "context.Context"
}
