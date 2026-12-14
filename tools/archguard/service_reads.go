package archguard

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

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
			name := archmap.SQLReadName(source)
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

// The write guard substitutes a Boolean marker for trusted authzsql calls.
// Treat builders' string results and Value.text operands as SQL outputs,
// including helpers that are not yet called. Follow their inputs backwards
// so diagnostic arguments and incomplete pieces of a concatenation stay out.
func recordAuthzReads(root string, pkg *packages.Package, record func(string, []string)) []error {
	var problems []error
	info := pkg.TypesInfo
	values := make(map[*types.Var]ast.Expr)
	scalars := make(map[*types.Var]bool)
	for _, file := range pkg.Syntax {
		maps.Copy(values, localSQLExpressions(pkg.Types, info, file).values)
		maps.Copy(scalars, scalarAssignments(file, info))
	}
	outputs, helpers := authzOutputs(pkg)
	var inspect func(ast.Expr)
	var template func(ast.Expr) string
	template = func(expr ast.Expr) string {
		if s, ok := constantSQLString(info, expr); ok {
			return s
		}
		switch e := ast.Unparen(expr).(type) {
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				return template(e.X) + template(e.Y)
			}
		case *ast.Ident:
			v, _ := info.Uses[e].(*types.Var)
			if init := values[v]; init != nil {
				return template(init)
			}
			if v != nil && (v.Kind() == types.LocalVar || v.Kind() == types.PackageVar) && !scalars[v] {
				problems = append(problems, fmt.Errorf("%s: authzsql template: dynamic SQL relation cannot be ruled out for %s", sqlCallLocation(root, pkg, e), e.Name))
			}
		case *ast.CallExpr:
			fn := typeutil.StaticCallee(info, e)
			if results := helpers[fn]; len(results) != 0 {
				delete(helpers, fn)
				for _, result := range results {
					inspect(result)
				}
			}
			if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && fn.Name() == "Sprintf" && len(e.Args) > 0 {
				for _, arg := range e.Args[1:] {
					inspect(arg)
				}
				return template(e.Args[0])
			}
			if info.Types[e.Fun].IsType() && len(e.Args) == 1 {
				return template(e.Args[0])
			}
			for _, arg := range e.Args {
				inspect(arg)
			}
		}
		return "%s"
	}
	inspect = func(expr ast.Expr) {
		basic, ok := info.TypeOf(expr).Underlying().(*types.Basic)
		if !ok || basic.Info()&types.IsString == 0 {
			return
		}
		source := template(expr)
		lower := strings.ToLower(source)
		if !strings.Contains(lower, "from") && !strings.Contains(lower, "join") && !strings.Contains(lower, "using") && !strings.Contains(lower, "table") {
			return
		}
		sources, err := archmap.SQLTemplateReads(source)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: authzsql template: %w", sqlCallLocation(root, pkg, expr), err))
		} else {
			record(pkg.PkgPath, sources)
		}
	}
	for _, expr := range outputs {
		inspect(expr)
	}
	return problems
}

// Public builders, standalone templates and Value.text feed SQL. A private
// helper used only to format a diagnostic is not a SQL output. Visit its
// results only if an output calls it, even from another file.
func authzOutputs(pkg *packages.Package) ([]ast.Expr, map[*types.Func][]ast.Expr) {
	info := pkg.TypesInfo
	var textField types.Object
	value := pkg.Types.Scope().Lookup("Value")
	var index []int
	if value != nil {
		textField, index, _ = types.LookupFieldOrMethod(value.Type(), false, pkg.Types, "text")
	}
	// A function passed around as a value can be invoked indirectly. Keep
	// it as a root unless all of its references are direct calls.
	refs := make(map[*types.Func]int)
	for _, obj := range info.Uses {
		if fn, ok := obj.(*types.Func); ok && fn.Pkg() == pkg.Types && !fn.Exported() {
			refs[fn]++
		}
	}
	for _, file := range pkg.Syntax {
		for node := range ast.Preorder(file) {
			if call, ok := node.(*ast.CallExpr); ok {
				if fn := typeutil.StaticCallee(info, call); refs[fn] > 0 {
					refs[fn]--
				}
			}
		}
	}
	helpers := make(map[*types.Func][]ast.Expr)
	for fn, count := range refs {
		if count == 0 {
			helpers[fn] = nil
		}
	}
	var outputs []ast.Expr
	for _, file := range pkg.Syntax {
		ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
			addResult := func(expr ast.Expr) {
				for i := len(stack) - 1; i >= 0; i-- {
					if decl, ok := stack[i].(*ast.FuncDecl); ok {
						fn, _ := info.Defs[decl.Name].(*types.Func)
						if _, ok := helpers[fn]; ok {
							helpers[fn] = append(helpers[fn], expr)
							return
						}
						break
					}
				}
				outputs = append(outputs, expr)
			}
			switch n := node.(type) {
			case *ast.ReturnStmt:
				for _, expr := range n.Results {
					addResult(expr)
				}
			case *ast.CompositeLit:
				t := unwrapNamedType(info.TypeOf(n))
				if t == nil || len(index) != 1 || t.Obj() != value {
					return true
				}
				for i, elt := range n.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok && info.Uses[key] == textField {
							outputs = append(outputs, kv.Value)
						}
					} else if i == index[0] {
						outputs = append(outputs, elt)
					}
				}
			case *ast.AssignStmt:
				if len(n.Lhs) != len(n.Rhs) {
					return true
				}
				for i, lhs := range n.Lhs {
					switch dst := ast.Unparen(lhs).(type) {
					case *ast.SelectorExpr:
						if textField != nil && info.Uses[dst.Sel] == textField {
							outputs = append(outputs, n.Rhs[i])
						}
					case *ast.Ident:
						if v, ok := info.Uses[dst].(*types.Var); ok && v.Kind() == types.ResultVar {
							addResult(n.Rhs[i])
						}
					}
				}
			}
			return true
		})
	}
	return outputs, helpers
}

// Only allow a mutable local as an operand when every assignment is a
// constant identifier. A hole in relation position is still rejected.
func scalarAssignments(file *ast.File, info *types.Info) map[*types.Var]bool {
	scalars := make(map[*types.Var]bool)
	for node := range ast.Preorder(file) {
		var targets []ast.Expr
		var scalar bool
		switch n := node.(type) {
		case *ast.ValueSpec:
			if len(n.Values) != 0 {
				for _, id := range n.Names {
					if v, ok := info.Defs[id].(*types.Var); ok {
						scalars[v] = false
					}
				}
			}
		case *ast.AssignStmt:
			targets = n.Lhs
			if len(n.Lhs) == 1 && len(n.Rhs) == 1 && n.Tok == token.ASSIGN {
				value, ok := constantSQLString(info, n.Rhs[0])
				scalar = ok && token.IsIdentifier(value)
			}
		case *ast.RangeStmt:
			targets = []ast.Expr{n.Key, n.Value}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				targets = []ast.Expr{n.X}
			}
		}
		for _, target := range targets {
			id, ok := ast.Unparen(target).(*ast.Ident)
			if !ok {
				continue
			}
			if v, ok := info.ObjectOf(id).(*types.Var); ok && v.Kind() == types.LocalVar {
				prev, seen := scalars[v]
				scalars[v] = scalar && (!seen || prev)
			}
		}
	}
	return scalars
}
