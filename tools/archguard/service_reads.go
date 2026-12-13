package archguard

import (
	"context"
	"fmt"
	"go/ast"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// serviceReads uses the same typed execution sites, static expressions and
// predicate checks as the write guard, indexed by the current schema.
func serviceReads(ctx context.Context, root, module string, managed []ManagedPackage, inventory archmap.SQLInventory) (map[string]map[string]bool, error) {
	reads := make(map[string]map[string]bool)
	registry := indexSQLRegistry(inventory)
	registry.recordReads = func(importPath string, sources []string) {
		path := strings.TrimPrefix(importPath, module+"/")
		for _, source := range sources {
			table := strings.TrimPrefix(source, "public.")
			if table == inventory.Ledger.Name || registry.owners[table] == "" {
				continue
			}
			if reads[path] == nil {
				reads[path] = make(map[string]bool)
			}
			reads[path][table] = true
		}
	}
	if err := checkPackageWrites(ctx, root, managed, registry); err != nil {
		return nil, err
	}
	return reads, nil
}

// The write guard substitutes a Boolean marker for trusted authzsql calls.
// Attribute their SQL templates to the builder package, once per table.
func recordAuthzReads(root string, pkg *packages.Package, file *ast.File, record func(string, []string)) []error {
	var problems []error
	ast.Inspect(file, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		source, ok := constantSQLString(pkg.TypesInfo, expr)
		if !ok {
			return true
		}
		// Visit only the outermost constant, including folded concatenations.
		lower := strings.ToLower(source)
		if !strings.Contains(lower, "from") && !strings.Contains(lower, "join") && !strings.Contains(lower, "using") {
			return false
		}
		sources, err := archmap.SQLFragmentReads(source)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: authzsql template: %w", sqlCallLocation(root, pkg, expr), err))
		} else {
			record(pkg.PkgPath, sources)
		}
		return false
	})
	return problems
}
