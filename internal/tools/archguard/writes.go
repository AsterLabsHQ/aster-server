package archguard

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"ones.local/backend/internal/tools/archmap"
)

// scanSQLPackages checks production call sites against the registry and returns
// the complete SQL and transaction debt multiset for budget verification.
func scanSQLPackages(ctx context.Context, root string, managed []ManagedPackage, registry writeRegistry) ([]string, error) {
	var imports []string
	policy := make(map[string]ManagedPackage)
	for _, unit := range managed {
		policy[unit.ImportPath] = unit
		imports = append(imports, unit.ImportPath)
	}
	if len(imports) == 0 {
		return nil, nil
	}
	loaded, err := packages.Load(&packages.Config{
		Context: ctx, Dir: root, Mode: packages.LoadSyntax, BuildFlags: []string{"-mod=readonly"},
		Env: append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPACKAGESDRIVER=off"),
	}, imports...)
	if err != nil {
		return nil, fmt.Errorf("load typed SQL call sites: %w", err)
	}
	var sites []string
	var errorsFound []error
	for _, pkg := range loaded {
		unit, ok := policy[pkg.PkgPath]
		if !ok {
			errorsFound = append(errorsFound, fmt.Errorf("unexpected typed package %s from the SQL scan", pkg.PkgPath))
			continue
		}
		delete(policy, pkg.PkgPath)
		for _, issue := range pkg.Errors {
			errorsFound = append(errorsFound, issue)
		}
		if len(pkg.Errors) != 0 {
			continue
		}
		if pkg.Types == nil || pkg.TypesInfo == nil || len(pkg.Syntax) == 0 {
			errorsFound = append(errorsFound, fmt.Errorf("no typed Go syntax for SQL scan of %s", pkg.PkgPath))
			continue
		}
		scan := sqlScan{entry: entrySQL(pkg.PkgPath), collectTransactions: true}
		for _, file := range pkg.Syntax {
			errorsFound = append(errorsFound, scan.checkSQLFile(root, pkg, file, unit, registry, nil)...)
		}
		sites = append(sites, scan.sites...)
		for site := range scan.entry {
			errorsFound = append(errorsFound, fmt.Errorf("unused entry SQL permission: %s", site))
		}
	}
	for _, name := range imports {
		if _, missing := policy[name]; missing {
			errorsFound = append(errorsFound, fmt.Errorf("SQL scan did not load managed package %s", name))
		}
	}
	slices.Sort(sites) // Retain multiplicity: a copied call consumes a second slot.
	return sites, errors.Join(errorsFound...)
}

type sqlVisitor func(ast.Node, []ast.Node, *resolvedSQL) error

func checkSQLFile(root string, pkg *packages.Package, file *ast.File, unit ManagedPackage, registry writeRegistry, visit sqlVisitor) []error {
	return new(sqlScan).checkSQLFile(root, pkg, file, unit, registry, visit)
}

// A single typed traversal checks SQL and optional target policy in the same
// lexical scope, including package initializers and nested closures. Only
// direct calls have a verifiable statement. Capturing the method separately
// (including passing it through aliases) is rejected at the point of capture.
func (scan *sqlScan) checkSQLFile(root string, pkg *packages.Package, file *ast.File, unit ManagedPackage, registry writeRegistry, visit sqlVisitor) []error {
	transactions, err := scan.transactions(root, pkg, file, unit)
	if err != nil {
		return []error{err}
	}
	var problems []error
	called := make(map[*ast.SelectorExpr]bool)
	expressions := localSQLExpressions(pkg.Types, pkg.TypesInfo, file)
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		if err := transactions.check(node, stack); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", sqlCallLocation(root, pkg, node), err))
		}
		var statement *resolvedSQL
		switch n := node.(type) {
		case *ast.TypeSpec:
			if err := checkRewriterDeclaration(pkg.TypesInfo, n); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", sqlCallLocation(root, pkg, n), err))
			}
		case *ast.CallExpr:
			if selector, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok {
				called[selector] = true
				sink := resolveSQLSink(pkg.TypesInfo.Selections[selector])
				if sink.kind != noSQLSink && unit.SQLMode != SQLUnmanaged {
					var err error
					statement, err = scan.inspectSQLCall(root, pkg, file, unit, registry, expressions, n, selector, stack, sink, transactions)
					if err != nil {
						problems = append(problems, fmt.Errorf("%s: %s: %w", sqlCallLocation(root, pkg, selector), selector.Sel.Name, err))
					}
				}
			}
		case *ast.SelectorExpr:
			if unit.SQLMode != SQLUnmanaged && !called[n] && resolveSQLSink(pkg.TypesInfo.Selections[n]).kind != noSQLSink {
				problems = append(problems, fmt.Errorf("%s: opaque SQL method value %s", sqlCallLocation(root, pkg, n), n.Sel.Name))
			}
		}
		if visit != nil {
			if err := visit(node, stack, statement); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", sqlCallLocation(root, pkg, node), err))
			}
		}
		return true
	})
	return problems
}

func (scan *sqlScan) inspectSQLCall(root string, pkg *packages.Package, file *ast.File, unit ManagedPackage, registry writeRegistry,
	expressions sqlExpressions, call *ast.CallExpr, selector *ast.SelectorExpr, stack []ast.Node, sink sqlSink, transactions transactionScope) (*resolvedSQL, error) {
	if err := checkRewriterArguments(pkg.TypesInfo, call); err != nil {
		return nil, err
	}
	site, err := scan.sqlSite(root, pkg, stack, unit, expressions, call, selector.Sel.Name, sink)
	if err != nil {
		return nil, err
	}
	if site != "" {
		scan.sites = append(scan.sites, site)
		if scan.entry[site] {
			delete(scan.entry, site)
			return nil, nil
		}
	}
	if approvedSchemaSQL(root, pkg, file, expressions, call, selector, unit, sink) {
		return nil, nil
	}
	if unit.SQLMode == SQLForbidden {
		return nil, fmt.Errorf("package %s cannot execute SQL directly", unit.ImportPath)
	}
	if sink.kind == opaqueSQLSink || sink.argument >= len(call.Args) {
		return nil, fmt.Errorf("opaque SQL execution path")
	}
	statement := call.Args[sink.argument]
	if sink.kind == sqlCopyTargetSink {
		target, err := resolveCopyTarget(expressions.info, statement)
		if err != nil {
			return nil, err
		}
		return nil, registry.verifyWrite(unit, "CopyFrom", target)
	}
	source, ok := expressions.resolve(statement)
	if !ok {
		return nil, fmt.Errorf("opaque SQL statement; a statically resolved statement is required")
	}
	effects, err := archmap.InspectRuntimeSQL(source.text, registry.routines, source.predicates)
	if err != nil {
		return nil, err
	}
	var problems []error
	if len(effects.Transaction) != 0 {
		operation := selector.Sel.Name + ":" + strings.Join(effects.Transaction, "+")
		problems = append(problems, transactions.record(stack, operation))
	}
	for _, write := range effects.Writes {
		problems = append(problems, registry.verifyWrite(unit, write.Operation, write.Table))
	}
	for _, routine := range effects.Routines {
		for _, table := range registry.writes[routine] {
			problems = append(problems, registry.verifyWrite(unit, "routine "+routine, table))
		}
	}
	return &source, errors.Join(problems...)
}

func sqlCallLocation(root string, pkg *packages.Package, node ast.Node) string {
	position := pkg.Fset.Position(node.Pos())
	path, err := filepath.Rel(root, position.Filename)
	if err != nil {
		path = position.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(path), position.Line)
}

type sqlSinkKind uint8

const (
	noSQLSink sqlSinkKind = iota
	sqlTextSink
	sqlCopyTargetSink
	opaqueSQLSink
)

type sqlSink struct {
	kind     sqlSinkKind
	argument int
}

func namedType(value types.Type) string {
	if named := unwrapNamedType(value); named != nil {
		return named.Obj().Name()
	}
	return ""
}

func qualifiedType(value types.Type) string {
	if named := unwrapNamedType(value); named != nil && named.Obj().Pkg() != nil {
		return named.Obj().Pkg().Path() + "." + named.Obj().Name()
	}
	return ""
}

func unwrapNamedType(value types.Type) *types.Named {
	value = types.Unalias(value)
	if pointer, ok := value.(*types.Pointer); ok {
		value = types.Unalias(pointer.Elem())
	}
	named, _ := value.(*types.Named)
	return named
}

func resolveCopyTarget(info *types.Info, expression ast.Expr) (string, error) {
	target, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok || len(target.Elts) < 1 || len(target.Elts) > 2 {
		return "", fmt.Errorf("opaque CopyFrom table identifier")
	}
	var names []string
	for _, part := range target.Elts {
		name, ok := constantSQLString(info, part)
		if !ok || name == "" || strings.ContainsAny(name, ".\"") {
			return "", fmt.Errorf("opaque CopyFrom table identifier")
		}
		names = append(names, name)
	}
	return strings.Join(names, "."), nil
}

func (registry writeRegistry) verifyWrite(unit ManagedPackage, operation, target string) error {
	if target == "" {
		return fmt.Errorf("%s has an unresolved target table", operation)
	}
	table := strings.TrimPrefix(target, "public.")
	owner := registry.owners[table]
	if owner == "" {
		return fmt.Errorf("%s targets an unregistered table %q", operation, target)
	}
	if unit.SQLMode == SQLReadOnly {
		return fmt.Errorf("read-only package %s cannot %s owned table %s (%s)", unit.ImportPath, operation, table, owner)
	}
	if unit.SQLMode != SQLOwned || owner != unit.Owner {
		return fmt.Errorf("table write ownership violation: %s cannot %s %s (owner %s, package owner %s)",
			unit.ImportPath, operation, table, owner, unit.Owner)
	}
	return nil
}
