package archguard

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// serviceReads uses the same typed execution sites, static expressions and
// predicate checks as the write guard, indexed by the current schema.
func serviceReads(root, module string, managed []ManagedPackage, loaded []*packages.Package, inventory archmap.SQLInventory) (map[string]map[string]bool, error) {
	reads := make(map[string]map[string]bool)
	registry := indexSQLRegistry(inventory)
	views := archmap.ViewTables(inventory)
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
			name := strings.TrimPrefix(source, "public.")
			record(name)
			for _, base := range views[name] {
				record(base)
			}
		}
	}
	if err := checkLoadedWrites(root, managed, loaded, registry); err != nil {
		return nil, err
	}
	return reads, nil
}

// The write guard substitutes a Boolean marker for trusted authzsql calls.
// Attribute their SQL templates to the builder package, once per table.
func recordAuthzReads(root string, pkg *packages.Package, file *ast.File, record func(string, []string)) []error {
	var problems []error
	// Keep concatenation holes visible even inside a partially static name.
	// Nested calls can contain their own templates, so visit those as well.
	var template func(ast.Expr) string
	template = func(expr ast.Expr) string {
		if s, ok := constantSQLString(pkg.TypesInfo, expr); ok {
			return s
		}
		if add, ok := ast.Unparen(expr).(*ast.BinaryExpr); ok && add.Op == token.ADD {
			return template(add.X) + template(add.Y)
		}
		return "%s"
	}
	ast.Inspect(file, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		source, constant := constantSQLString(pkg.TypesInfo, expr)
		if !constant {
			if add, ok := expr.(*ast.BinaryExpr); !ok || add.Op != token.ADD {
				return true
			}
			source = template(expr)
		}
		lower := strings.ToLower(source)
		if !strings.Contains(lower, "from") && !strings.Contains(lower, "join") && !strings.Contains(lower, "using") && !strings.Contains(lower, "table") {
			return !constant
		}
		sources, err := archmap.SQLTemplateReads(source)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: authzsql template: %w", sqlCallLocation(root, pkg, expr), err))
		} else {
			record(pkg.PkgPath, sources)
		}
		return !constant
	})
	return problems
}
