package archguard

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// Each return path of a builder is a possible template. nil means the
// expression is opaque, never an empty string or a safe predicate.
type templates []string

func (left templates) concat(right templates) templates {
	// Bound expansion of nested helpers with multiple return paths.
	if len(left)*len(right) > 128 {
		return nil
	}
	var result templates
	for _, a := range left {
		for _, b := range right {
			result = append(result, a+b)
		}
	}
	return result
}

type authzScanner struct {
	info        *types.Info
	functions   map[*types.Func]*ast.FuncDecl
	active      map[*types.Func]bool
	diagnostics map[ast.Node]bool
	text        types.Object
	textIndex   int
	check       func(ast.Node, templates)
}

func recordAuthzReads(root string, pkg *packages.Package, record func(string, []string)) []error {
	var problems []error
	info := pkg.TypesInfo
	scan := &authzScanner{
		info: info, functions: make(map[*types.Func]*ast.FuncDecl),
		active: make(map[*types.Func]bool), diagnostics: diagnosticNodes(pkg),
	}
	if value := pkg.Types.Scope().Lookup("Value"); value != nil {
		field, index, _ := types.LookupFieldOrMethod(value.Type(), false, pkg.Types, "text")
		if len(index) == 1 {
			scan.text, scan.textIndex = field, index[0]
		}
	}
	reject := func(node ast.Node) {
		problems = append(problems, fmt.Errorf("%s: authzsql template: dynamic SQL relation cannot be ruled out", sqlCallLocation(root, pkg, node)))
	}
	scan.check = func(node ast.Node, values templates) {
		if len(values) == 0 {
			reject(node)
			return
		}
		for _, source := range values {
			reads, err := archmap.SQLTemplateReads(source)
			if err != nil {
				reject(node)
				return
			}
			record(pkg.PkgPath, reads)
		}
	}

	// A private string helper used only by direct calls is evaluated in
	// its caller's context. In particular, a prefix ending in FROM may be
	// completed there, and diagnostic helpers do not become SQL roots.
	refs := make(map[*types.Func]int)
	for _, obj := range info.Uses {
		if fn, ok := obj.(*types.Func); ok && fn.Pkg() == pkg.Types {
			refs[fn]++
		}
	}
	var roots []*types.Func
	for _, file := range pkg.Syntax {
		for node := range ast.Preorder(file) {
			switch n := node.(type) {
			case *ast.FuncDecl:
				fn := info.Defs[n.Name].(*types.Func)
				scan.functions[fn] = n
				roots = append(roots, fn)
			case *ast.CallExpr:
				if fn := typeutil.StaticCallee(info, n); fn != nil && fn.Pkg() == pkg.Types {
					refs[fn]--
				}
			}
		}
		// Independent of the supported template forms, retain every table
		// visible in a literal. Quoted tokens may span literals (e.g. ->'
		// + key + '), so syntax is checked on the assembled output.
		ast.Inspect(file, func(node ast.Node) bool {
			if scan.diagnostics[node] {
				return false
			}
			switch n := node.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					source, _ := constantSQLString(info, n)
					reads, _ := archmap.SQLFragmentReads(source)
					record(pkg.PkgPath, reads)
				}
			}
			return true
		})
	}
	for _, file := range pkg.Syntax {
		scan.walk(file, nil, nil, true)
	}
	for _, fn := range roots {
		if scan.diagnostics[scan.functions[fn]] {
			continue
		}
		count, referenced := refs[fn]
		results := fn.Signature().Results()
		if !fn.Exported() && referenced && count == 0 && results.Len() == 1 && isAuthzString(results.At(0).Type()) {
			continue
		}
		scan.function(fn, nil, true)
	}
	return problems
}

func diagnosticCall(info *types.Info, call *ast.CallExpr) bool {
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && info.Uses[id] == types.Universe.Lookup("panic") {
		return true
	}
	fn := typeutil.StaticCallee(info, call)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "fmt":
		return fn.Name() == "Errorf"
	case "log", "log/slog", "github.com/go-kratos/kratos/v3/log":
		return true
	}
	return false
}

func isAuthzString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// Propagate exclusions only through declarations used exclusively by
// diagnostics. Shared operands and unused SQL literals stay in the scan.
func diagnosticNodes(pkg *packages.Package) map[ast.Node]bool {
	info := pkg.TypesInfo
	skip := make(map[ast.Node]bool)
	definitions := make(map[types.Object]ast.Node)
	uses := make(map[types.Object]int)
	for _, obj := range info.Uses {
		uses[obj]++
	}
	var queue []ast.Node
	for _, file := range pkg.Syntax {
		for node := range ast.Preorder(file) {
			switch n := node.(type) {
			case *ast.FuncDecl:
				if !n.Name.IsExported() {
					definitions[info.Defs[n.Name]] = n
				}
			case *ast.ValueSpec:
				if len(n.Names) == 1 && len(n.Values) == 1 && !n.Names[0].IsExported() {
					definitions[info.Defs[n.Names[0]]] = n.Values[0]
				}
			case *ast.AssignStmt:
				if len(n.Lhs) == 1 && len(n.Rhs) == 1 && n.Tok == token.DEFINE {
					if id, ok := n.Lhs[0].(*ast.Ident); ok {
						definitions[info.Defs[id]] = n.Rhs[0]
					}
				}
			case *ast.CallExpr:
				if diagnosticCall(info, n) {
					queue = append(queue, n)
				}
			}
		}
	}
	for len(queue) != 0 {
		node := queue[0]
		queue = queue[1:]
		ast.Inspect(node, func(child ast.Node) bool {
			if child == nil || skip[child] {
				return false
			}
			skip[child] = true
			if id, ok := child.(*ast.Ident); ok {
				obj := info.Uses[id]
				if def := definitions[obj]; obj != nil && def != nil {
					uses[obj]--
					if uses[obj] == 0 {
						queue = append(queue, def)
					}
				}
			}
			return true
		})
	}
	return skip
}

// Branches that only select constant identifiers retain all candidates,
// including the preceding value if the branch is not taken.
func scalarChoices(previous, next templates) templates {
	if len(previous) == 0 || len(next) == 0 {
		return nil
	}
	choices := append(slices.Clone(previous), next...)
	for _, choice := range choices {
		if choice != "" && !token.IsIdentifier(choice) {
			return nil
		}
	}
	return choices
}

// Keep one environment per invocation. Value variables hold their text
// field, so v.text += suffix observes the same preceding writes as s +=.
type authzFrame struct {
	*authzScanner
	values map[*types.Var]templates
}

func (s *authzScanner) function(fn *types.Func, args []templates, root bool) templates {
	decl := s.functions[fn]
	if decl == nil || decl.Body == nil || s.active[fn] {
		return nil
	}
	s.active[fn] = true
	defer delete(s.active, fn)
	// These two checked scalar constructors validate their input before
	// exposing it as an operand. They still cannot supply a relation name.
	if fn.Signature().Recv() == nil && (fn.Name() == "Ref" || fn.Name() == "identifier") && fn.Signature().Params().Len() == 1 {
		args = []templates{{"%s"}}
	}
	return s.walk(decl.Body, fn.Signature(), args, root)
}

func (s *authzScanner) walk(body ast.Node, sig *types.Signature, args []templates, root bool) templates {
	f := authzFrame{s, make(map[*types.Var]templates)}
	if sig != nil {
		for i := range sig.Params().Len() {
			param := sig.Params().At(i)
			if !isAuthzString(param.Type()) {
				continue
			}
			if i < len(args) {
				f.values[param] = args[i]
			} else {
				f.values[param] = templates{archmap.SQLTemplateOperand}
			}
		}
		for i := range sig.Results().Len() {
			f.values[sig.Results().At(i)] = templates{""}
		}
	}
	var results templates
	unknown := false
	emit := func(node ast.Node, values templates) {
		if root {
			s.check(node, values)
		}
		unknown = unknown || len(values) == 0
		results = append(results, values...)
	}
	ast.PreorderStack(body, nil, func(node ast.Node, stack []ast.Node) bool {
		if s.diagnostics[node] {
			return false
		}
		switch n := node.(type) {
		case *ast.FuncDecl:
			return false
		case *ast.FuncLit:
			// Closure execution order is unknown. A write or address escape
			// invalidates the captured value even for a named bare return.
			for child := range ast.Preorder(n.Body) {
				var targets []ast.Expr
				switch op := child.(type) {
				case *ast.AssignStmt:
					targets = op.Lhs
				case *ast.RangeStmt:
					targets = []ast.Expr{op.Key, op.Value}
				case *ast.UnaryExpr:
					if op.Op == token.AND {
						targets = []ast.Expr{op.X}
					}
				}
				for _, target := range targets {
					v, _ := f.target(target)
					delete(f.values, v)
				}
			}
			s.walk(n.Body, s.info.TypeOf(n).(*types.Signature), nil, true)
			return false
		case *ast.ValueSpec:
			for i, name := range n.Names {
				v, _ := s.info.Defs[name].(*types.Var)
				if v == nil || v.Kind() == types.PackageVar {
					continue
				}
				if len(n.Values) == 0 {
					f.values[v] = templates{""}
				} else if len(n.Values) == len(n.Names) {
					f.values[v] = f.expr(n.Values[i])
				}
			}
		case *ast.AssignStmt:
			// Evaluate all RHSs before replacing any of the targets.
			rhs := make([]templates, len(n.Lhs))
			if len(n.Rhs) == len(n.Lhs) {
				for i, expr := range n.Rhs {
					rhs[i] = f.expr(expr)
				}
			}
			for i, lhs := range n.Lhs {
				v, field := f.target(lhs)
				value := rhs[i]
				if n.Tok == token.ADD_ASSIGN {
					value = f.values[v].concat(value)
				}
				if v != nil {
					// A conditional write to an outer variable has no single
					// reaching definition. Only closed scalar choices survive.
					if block, ok := stack[len(stack)-1].(*ast.BlockStmt); !ok || block != body && v.Pos() < block.Pos() {
						value = scalarChoices(f.values[v], value)
					}
					f.values[v] = value
				}
				if field && !f.followedByAppend(stack, n, v) {
					s.check(lhs, value)
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				v, field := f.target(n.X)
				delete(f.values, v)
				if field {
					s.check(n, nil)
				}
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{n.Key, n.Value} {
				v, _ := f.target(target)
				delete(f.values, v)
			}
		case *ast.CompositeLit:
			if text := s.valueText(n); text != nil {
				s.check(text, f.expr(text))
			}
		case *ast.ReturnStmt:
			for i := range sig.Results().Len() {
				result := sig.Results().At(i)
				if !isAuthzString(result.Type()) && (root || !s.isValue(result.Type())) {
					continue
				}
				switch len(n.Results) {
				case 0:
					emit(n, f.values[result])
				case sig.Results().Len():
					emit(n.Results[i], f.expr(n.Results[i]))
				default:
					emit(n, nil)
				}
			}
		}
		return true
	})
	if unknown {
		return nil
	}
	return results
}

func (f authzFrame) followedByAppend(stack []ast.Node, stmt *ast.AssignStmt, v *types.Var) bool {
	block, ok := stack[len(stack)-1].(*ast.BlockStmt)
	if !ok || v == nil {
		return false
	}
	i := slices.Index(block.List, ast.Stmt(stmt))
	if i < 0 || i+1 >= len(block.List) {
		return false
	}
	next, ok := block.List[i+1].(*ast.AssignStmt)
	if !ok || next.Tok != token.ADD_ASSIGN {
		return false
	}
	target, field := f.target(next.Lhs[0])
	return field && target == v
}

func (f authzFrame) target(expr ast.Expr) (*types.Var, bool) {
	field := false
	if sel, ok := ast.Unparen(expr).(*ast.SelectorExpr); ok && f.text != nil && f.info.Uses[sel.Sel] == f.text {
		field, expr = true, sel.X
	}
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		v, _ := f.info.ObjectOf(id).(*types.Var)
		return v, field
	}
	return nil, field
}

func (s *authzScanner) isValue(typ types.Type) bool {
	t := unwrapNamedType(typ)
	return s.text != nil && t != nil && t.Obj() == s.text.Pkg().Scope().Lookup("Value")
}

func (s *authzScanner) valueText(lit *ast.CompositeLit) ast.Expr {
	if !s.isValue(s.info.TypeOf(lit)) {
		return nil
	}
	for i, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && s.info.Uses[id] == s.text {
				return kv.Value
			}
		} else if i == s.textIndex {
			return elt
		}
	}
	return nil
}

func (f authzFrame) expr(expr ast.Expr) templates {
	if value, ok := constantSQLString(f.info, expr); ok {
		return templates{value}
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return f.expr(e.X).concat(f.expr(e.Y))
		}
	case *ast.Ident:
		v, _ := f.info.ObjectOf(e).(*types.Var)
		if v == nil || v.Kind() == types.PackageVar {
			return nil
		}
		return f.values[v]
	case *ast.CompositeLit:
		if text := f.valueText(e); text != nil {
			return f.expr(text)
		}
	case *ast.SelectorExpr:
		if v, field := f.target(e); field {
			if value, ok := f.values[v]; ok {
				return value
			}
			if v != nil && (v.Kind() == types.LocalVar || v.Kind() == types.PackageVar) {
				return nil
			}
			return templates{"%s"}
		}
		if t := unwrapNamedType(f.info.TypeOf(e.X)); t != nil && t.Obj().Name() == "Alias" && e.Sel.Name == "name" {
			return templates{"%s"}
		}
	case *ast.CallExpr:
		if f.info.Types[e.Fun].IsType() && len(e.Args) == 1 {
			return f.expr(e.Args[0])
		}
		fn := typeutil.StaticCallee(f.info, e)
		if fn == nil || fn.Pkg() == nil {
			return nil
		}
		switch fn.Pkg().Path() {
		case "strings":
			if fn.Name() == "Join" && len(e.Args) == 2 {
				list, ok := ast.Unparen(e.Args[0]).(*ast.CompositeLit)
				sep, static := constantSQLString(f.info, e.Args[1])
				if !ok || !static {
					return nil
				}
				result := templates{""}
				for i, arg := range list.Elts {
					if i != 0 {
						result = result.concat(templates{sep})
					}
					result = result.concat(f.expr(arg))
				}
				return result
			}
		case "fmt":
			if fn.Name() == "Sprintf" && len(e.Args) > 0 {
				return f.sprintf(e.Args)
			}
		case "strconv":
			if fn.Name() == "Itoa" {
				return templates{"%s"}
			}
		case authzSQLImport:
			results := fn.Signature().Results()
			if results.Len() != 1 || (!isAuthzString(results.At(0).Type()) && !f.isValue(results.At(0).Type())) {
				return nil
			}
			args := make([]templates, len(e.Args))
			for i, arg := range e.Args {
				if isAuthzString(f.info.TypeOf(arg)) {
					args[i] = f.expr(arg)
				}
			}
			return f.function(fn, args, false)
		}
	}
	return nil
}

// Only the string substitutions used by SQL builders are supported.
// Substitute before scanning, including repeated and indexed arguments.
func (f authzFrame) sprintf(args []ast.Expr) templates {
	formats := f.expr(args[0])
	if len(formats) != 1 || strings.Contains(formats[0], archmap.SQLTemplateOperand) {
		return nil
	}
	format := formats[0]
	result, index := templates{""}, 1
	for {
		text, rest, found := strings.Cut(format, "%")
		result = result.concat(templates{text})
		if !found {
			return result
		}
		if strings.HasPrefix(rest, "%") {
			result = result.concat(templates{"%"})
			format = rest[1:]
			continue
		}
		if strings.HasPrefix(rest, "[") {
			number, tail, ok := strings.Cut(rest[1:], "]")
			if !ok {
				return nil
			}
			index, _ = strconv.Atoi(number)
			rest = tail
		}
		if index < 1 || index >= len(args) || len(rest) == 0 || (rest[0] != 's' && rest[0] != 'v') {
			return nil
		}
		result = result.concat(f.expr(args[index]))
		index++
		format = rest[1:]
	}
}
