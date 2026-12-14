package archguard

import (
	"errors"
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
	uncertain   map[*types.Var]bool
	lastWrite   map[*types.Var]token.Pos
	check       func(ast.Node, templates, bool)
}

func recordAuthzReads(root string, pkg *packages.Package, registry writeRegistry) []error {
	var problems []error
	info := pkg.TypesInfo
	scan := &authzScanner{
		info: info, functions: make(map[*types.Func]*ast.FuncDecl),
		uncertain: make(map[*types.Var]bool), lastWrite: make(map[*types.Var]token.Pos),
		active: make(map[*types.Func]bool), diagnostics: diagnosticNodes(pkg),
	}
	if value := pkg.Types.Scope().Lookup("Value"); value != nil {
		field, index, _ := types.LookupFieldOrMethod(value.Type(), false, pkg.Types, "text")
		if len(index) == 1 {
			scan.text, scan.textIndex = field, index[0]
		}
	}
	// A CTE referenced by one literal can be declared in a later file.
	ctes := make(map[string]bool)
	var roots []*types.Func
	for _, file := range pkg.Syntax {
		scan.captureWrites(file)
		ast.Inspect(file, func(node ast.Node) bool {
			if scan.diagnostics[node] {
				return false
			}
			switch n := node.(type) {
			case *ast.FuncDecl:
				fn := info.Defs[n.Name].(*types.Func)
				scan.functions[fn] = n
				roots = append(roots, fn)
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					source, _ := constantSQLString(info, n)
					fragment, _ := archmap.InspectSQLTemplate(source, false)
					for _, name := range fragment.CTEs {
						ctes[name] = true
					}
				}
			}
			return true
		})
	}

	reported := make(map[string]bool)
	report := func(node ast.Node, reason string) {
		message := sqlCallLocation(root, pkg, node) + ": authzsql template: " + reason
		if !reported[message] {
			problems = append(problems, errors.New(message))
			reported[message] = true
		}
	}
	scan.check = func(node ast.Node, values templates, complete bool) {
		const dynamic = "dynamic SQL relation cannot be ruled out"
		if len(values) == 0 {
			report(node, dynamic)
		}
		for _, source := range values {
			fragment, err := archmap.InspectSQLTemplate(source, complete)
			if err != nil {
				report(node, dynamic)
			}
			for _, relation := range slices.Concat(fragment.Reads, fragment.Targets) {
				name := archmap.SQLReadName(relation)
				_, table := registry.owners[name]
				_, view := registry.views[name]
				if !table && !view && !registry.routines[name] && !ctes[relation] && !slices.Contains(fragment.Aliases, relation) {
					report(node, fmt.Sprintf("unknown relation %q", relation))
				}
			}
			for _, call := range fragment.Functions {
				// PostgreSQL set-returning functions used by the predicates
				// have no migration entry and do not read application tables.
				switch strings.TrimPrefix(call, "pg_catalog.") {
				case "jsonb_array_elements", "jsonb_array_elements_text", "unnest":
					continue
				}
				if !registry.routines[archmap.SQLReadName(call)] {
					report(node, fmt.Sprintf("unknown relation %q", call))
				}
			}
			registry.recordReads(pkg.PkgPath, fragment.Reads)
		}
	}
	for _, file := range pkg.Syntax {
		scan.frame().walk(file, nil, nil, true)
	}
	for _, fn := range roots {
		scan.function(fn, nil, true)
	}
	return problems
}

// diagnosticArgs is the closed list of message positions. Use the typed
// callee so renamed imports work and unrelated methods cannot opt out.
func diagnosticArgs(info *types.Info, call *ast.CallExpr) []ast.Expr {
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && info.Uses[id] == types.Universe.Lookup("panic") {
		return call.Args
	}
	fn := typeutil.StaticCallee(info, call)
	if fn == nil || fn.Pkg() == nil {
		return nil
	}
	args := call.Args
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr && len(args) > 0 {
			args = args[1:]
		}
	}
	// Print-style arguments all form the message. For structured logs
	// leave the context, level and attributes in the regular scan.
	message := -1
	switch fn.Pkg().Path() {
	case "errors":
		if fn.Name() == "New" {
			return args
		}
	case "fmt":
		if fn.Name() == "Errorf" {
			return args
		}
	case "log":
		switch fn.Name() {
		case "Print", "Printf", "Println", "Panic", "Panicf", "Panicln", "Fatal", "Fatalf", "Fatalln":
			return args
		case "Output":
			message = 1
		}
	case "log/slog", "github.com/go-kratos/kratos/v3/log":
		switch fn.Name() {
		case "Debug", "Info", "Warn", "Error":
			message = 0
		case "DebugContext", "InfoContext", "WarnContext", "ErrorContext":
			message = 1
		case "Log", "LogAttrs", "NewRecord":
			message = 2
		}
	}
	if message >= 0 && message < len(args) {
		return args[message : message+1]
	}
	return nil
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
				for _, arg := range diagnosticArgs(info, n) {
					queue = append(queue, arg)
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
	cache  map[ast.Expr]templates
}

func (s *authzScanner) frame() authzFrame {
	return authzFrame{s, make(map[*types.Var]templates), make(map[ast.Expr]templates)}
}

// Capture and escape are properties of the variable, independent of
// declaration and call order. A later assignment cannot revoke an alias.
func (s *authzScanner) captureWrites(file *ast.File) {
	f := authzFrame{authzScanner: s}
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		var targets []ast.Expr
		switch n := node.(type) {
		case *ast.AssignStmt:
			targets = n.Lhs
		case *ast.RangeStmt:
			targets = []ast.Expr{n.Key, n.Value}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				if v, _ := f.target(n.X); v != nil {
					s.uncertain[v] = true
				}
			}
		}
		for _, target := range targets {
			v, _ := f.target(target)
			if v == nil {
				continue
			}
			s.lastWrite[v] = target.Pos()
			for _, parent := range slices.Backward(stack) {
				if closure, ok := parent.(*ast.FuncLit); ok {
					if v.Pos() < closure.Pos() {
						s.uncertain[v] = true
					}
					break
				}
			}
		}
		return true
	})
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
		args = []templates{{archmap.SQLTemplateScalar}}
	}
	return s.frame().walk(decl.Body, fn.Signature(), args, root)
}

func (f authzFrame) walk(body ast.Node, sig *types.Signature, args []templates, root bool) templates {
	s := f.authzScanner
	if sig != nil {
		if recv := sig.Recv(); recv != nil {
			if len(args) > 0 {
				f.values[recv], args = args[0], args[1:]
			} else if s.isValue(recv.Type()) {
				// Value.text is private. Its constructors and writes are checked
				// independently, so a caller-supplied Value is a scalar only.
				f.values[recv] = templates{archmap.SQLTemplateScalar}
			}
		}
		for i := range sig.Params().Len() {
			param := sig.Params().At(i)
			switch {
			case i < len(args):
				f.values[param] = args[i]
			case isAuthzString(param.Type()):
				f.values[param] = templates{archmap.SQLTemplateOperand}
			case s.isValue(param.Type()):
				f.values[param] = templates{archmap.SQLTemplateScalar}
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
			s.check(node, values, true)
		}
		unknown = unknown || len(values) == 0
		results = append(results, values...)
	}
	var stack []ast.Node
	ast.Inspect(body, func(node ast.Node) bool {
		if node != nil {
			if s.diagnostics[node] {
				return false
			}
			switch n := node.(type) {
			case *ast.FuncDecl:
				return false
			case *ast.FuncLit:
				// A closure captures variables, not snapshots. Carry a known
				// prefix into its body only if no later write can replace it.
				closure := s.frame()
				for v, value := range f.values {
					if s.lastWrite[v] < n.Pos() && !s.uncertain[v] {
						closure.values[v] = value
					}
				}
				closure.walk(n.Body, s.info.TypeOf(n).(*types.Signature), nil, true)
				return false
			case *ast.RangeStmt:
				for _, target := range []ast.Expr{n.Key, n.Value} {
					v, _ := f.target(target)
					delete(f.values, v)
				}
			}
			stack = append(stack, node)
			return true
		}

		// Visit every string value, including arguments and container
		// elements, before applying any writes from its enclosing statement.
		node, stack = stack[len(stack)-1], stack[:len(stack)-1]
		if expr, ok := node.(ast.Expr); ok && root {
			if tv := s.info.Types[expr]; tv.IsValue() && isAuthzString(tv.Type) {
				s.check(expr, f.expr(expr), false)
			}
		}
		switch n := node.(type) {
		case *ast.ValueSpec:
			rhs := f.assignment(n.Values, len(n.Names), root)
			for i, name := range n.Names {
				v, _ := s.info.Defs[name].(*types.Var)
				if v == nil || v.Kind() == types.PackageVar {
					continue
				}
				if len(n.Values) == 0 {
					f.values[v] = templates{""}
				} else {
					f.values[v] = rhs[i]
				}
			}
		case *ast.AssignStmt:
			rhs := f.assignment(n.Rhs, len(n.Lhs), root)
			for i, lhs := range n.Lhs {
				v, field := f.target(lhs)
				value := rhs[i]
				if n.Tok == token.ADD_ASSIGN {
					value = f.lookup(v).concat(value)
					if root && isAuthzString(s.info.TypeOf(lhs)) {
						s.check(lhs, value, false)
					}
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
					s.check(lhs, value, true)
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				if _, field := f.target(n.X); field {
					s.check(n, nil, true)
				}
			}
		case *ast.CompositeLit:
			if text := s.valueText(n); text != nil {
				s.check(text, f.expr(text), true)
			}
		case *ast.ReturnStmt:
			for i := range sig.Results().Len() {
				result := sig.Results().At(i)
				typ := result.Type()
				if len(n.Results) == sig.Results().Len() && isAuthzString(s.info.TypeOf(n.Results[i])) {
					typ = s.info.TypeOf(n.Results[i])
				}
				if !isAuthzString(typ) && !s.isValue(typ) {
					continue
				}
				switch len(n.Results) {
				case 0:
					emit(n, f.lookup(result))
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

// String initializers have already been checked by the expression walk.
func (f authzFrame) assignment(exprs []ast.Expr, count int, root bool) []templates {
	rhs := make([]templates, count)
	for i, expr := range exprs {
		if f.diagnostics[expr] {
			continue
		}
		typ := f.info.TypeOf(expr)
		if !isAuthzString(typ) && !f.isValue(typ) {
			continue
		}
		if len(exprs) == count {
			rhs[i] = f.expr(expr)
		}
		if root && f.isValue(typ) {
			f.check(expr, rhs[i], false)
		}
	}
	return rhs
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

func (f authzFrame) lookup(v *types.Var) templates {
	if v == nil || v.Kind() == types.PackageVar || f.uncertain[v] {
		return nil
	}
	return f.values[v]
}

// Share the result of each independent check with its enclosing builder.
func (f authzFrame) expr(expr ast.Expr) templates {
	if value, ok := f.cache[expr]; ok {
		return value
	}
	value := f.resolve(expr)
	if len(value) == 0 {
		// Losing an entire string builder (for example an unsupported
		// format) also loses the SQL around its operands. Refuse it even
		// if the enclosing assignment is subsequently overwritten.
		switch ast.Unparen(expr).(type) {
		case *ast.CallExpr, *ast.BinaryExpr:
			if isAuthzString(f.info.TypeOf(expr)) {
				f.check(expr, nil, false)
			}
		}
		value = templates{archmap.SQLTemplateOperand}
	}
	f.cache[expr] = value
	return value
}

func (f authzFrame) resolve(expr ast.Expr) templates {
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
		return f.lookup(v)
	case *ast.IndexExpr:
		// Container elements are checked at construction. A lookup still
		// needs the normal operand position check in the consuming SQL.
		return templates{archmap.SQLTemplateOperand}
	case *ast.CompositeLit:
		if text := f.valueText(e); text != nil {
			return f.expr(text)
		}
	case *ast.SelectorExpr:
		if f.text != nil && f.info.Uses[e.Sel] == f.text {
			return f.expr(e.X)
		}
		if f.isValue(f.info.TypeOf(e)) {
			// Rule.reference and GroupIDs.value are private Value operands
			// constructed by the same checked builders.
			if t := unwrapNamedType(f.info.TypeOf(e.X)); t != nil && t.Obj().Pkg() == f.text.Pkg() &&
				(t.Obj().Name() == "Rule" && e.Sel.Name == "reference" || t.Obj().Name() == "GroupIDs" && e.Sel.Name == "value") {
				return templates{archmap.SQLTemplateScalar}
			}
		}
		if t := unwrapNamedType(f.info.TypeOf(e.X)); t != nil && t.Obj().Name() == "Alias" && e.Sel.Name == "name" {
			return templates{archmap.SQLTemplateScalar}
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
				return templates{archmap.SQLTemplateScalar}
			}
		case authzSQLImport:
			results := fn.Signature().Results()
			if results.Len() != 1 || (!isAuthzString(results.At(0).Type()) && !f.isValue(results.At(0).Type())) {
				return nil
			}
			var args []templates
			if fn.Signature().Recv() != nil {
				sel, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr)
				if !ok || f.info.Selections[sel] == nil {
					return nil
				}
				// A method expression already has the receiver as argument 0.
				if f.info.Selections[sel].Kind() == types.MethodVal {
					args = append(args, f.expr(sel.X))
				}
			}
			for _, arg := range e.Args {
				args = append(args, f.expr(arg))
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
	if len(formats) != 1 || strings.ContainsAny(formats[0], archmap.SQLTemplateOperand+archmap.SQLTemplateScalar) {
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
