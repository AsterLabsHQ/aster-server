package archguard

import (
	"go/ast"
	"go/constant"
	"go/types"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// serviceReads uses the same typed execution sites, static expressions and
// predicate checks as the write guard, indexed by the current schema.
func serviceReads(root, module string, managed []ManagedPackage, loaded []*packages.Package, inventory archmap.SQLInventory) (map[string]map[string]bool, error) {
	return scanServiceSQL(root, module, managed, loaded, inventory, nil)
}

func scanServiceSQL(root, module string, managed []ManagedPackage, loaded []*packages.Package, inventory archmap.SQLInventory, record func(ast.Node, archmap.RuntimeSQL)) (map[string]map[string]bool, error) {
	reads := make(map[string]map[string]bool)
	registry := indexSQLRegistry(inventory)
	registry.recordEffects = record
	registry.views = archmap.ViewTables(inventory)
	registry.recordReads = func(importPath string, sources []string) {
		path := strings.TrimPrefix(importPath, module+"/")
		record := func(table string) {
			if table == inventory.Ledger.Name || registry.owners[table] == "" {
				return
			}
			if reads[path] == nil {
				reads[path] = make(map[string]bool)
			}
			reads[path][table] = true
		}
		for _, source := range sources {
			name := archmap.SQLReadName(source)
			record(name)
			for _, base := range registry.views[name] {
				record(base)
			}
		}
	}
	if err := checkLoadedWrites(root, managed, loaded, registry); err != nil {
		return nil, err
	}
	return reads, nil
}

// Keep constant aliases across files. Go folds them to a single value, which
// is enough for the caller's reads but loses the builder's attribution.
func packageSQLConstants(pkg *packages.Package) map[*types.Const]ast.Expr {
	values := make(map[*types.Const]ast.Expr)
	for _, file := range pkg.Syntax {
		for node := range ast.Preorder(file) {
			spec, ok := node.(*ast.ValueSpec)
			if !ok || len(spec.Values) != len(spec.Names) {
				continue
			}
			for i, name := range spec.Names {
				if c, ok := pkg.TypesInfo.Defs[name].(*types.Const); ok {
					values[c] = spec.Values[i]
				}
			}
		}
	}
	return values
}

// Only attribute exported fragments reached from a typed SQL argument.
func (locals sqlExpressions) recordAuthzConstants(expr ast.Expr, constants map[*types.Const]ast.Expr, record func(string, []string)) error {
	for node := range ast.Preorder(expr) {
		id, ok := node.(*ast.Ident)
		if !ok {
			continue
		}
		var init ast.Expr
		switch obj := locals.info.Uses[id].(type) {
		case *types.Var:
			init = locals.values[obj]
		case *types.Const:
			init = constants[obj]
			if obj.Pkg() != nil && obj.Pkg().Path() == authzSQLImport && obj.Val().Kind() == constant.String {
				source := constant.StringVal(obj.Val())
				if source == "" {
					continue
				}
				// This is already a constant part of a checked statement, not
				// a format string. Its surrounding syntax may be in the caller.
				tables, err := archmap.SQLFragmentReads(source)
				if err != nil {
					return err
				}
				record(authzSQLImport, tables)
			}
		}
		if init != nil {
			if err := locals.recordAuthzConstants(init, constants, record); err != nil {
				return err
			}
		}
	}
	return nil
}
