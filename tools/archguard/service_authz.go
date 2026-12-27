package archguard

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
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
	parts       map[ast.Expr]bool
	joins       map[*ast.CallExpr]*ast.CompositeLit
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
		active: make(map[*types.Func]bool), parts: make(map[ast.Expr]bool), joins: make(map[*ast.CallExpr]*ast.CompositeLit),
	}
	if value := pkg.Types.Scope().Lookup("Value"); value != nil {
		field, index, _ := types.LookupFieldOrMethod(value.Type(), false, pkg.Types, "text")
		if len(index) == 1 {
			scan.text, scan.textIndex = field, index[0]
		}
	}
	// Constant subexpressions can declare CTEs even inside a larger builder.
	ctes := make(map[string]bool)
	scan.diagnostics = scan.diagnosticNodes(pkg)
	for _, file := range pkg.Syntax {
		ast.Inspect(file, func(node ast.Node) bool {
			if scan.diagnostics[node] {
				return false
			}
			switch n := node.(type) {
			case *ast.FuncDecl:
				scan.functions[info.Defs[n.Name].(*types.Func)] = n
			case *ast.ParenExpr:
				scan.parts[n.X] = true
			case *ast.BinaryExpr:
				if n.Op == token.ADD {
					scan.parts[n.X], scan.parts[n.Y] = true, true
				}
			case *ast.CallExpr:
				fn := typeutil.StaticCallee(info, n)
				var parts []ast.Expr
				switch {
				case info.Types[n.Fun].IsType() && isAuthzString(info.TypeOf(n)), fn != nil && fn.FullName() == "fmt.Sprintf":
					parts = n.Args
				case fn != nil && fn.FullName() == "strings.Join" && len(n.Args) == 2:
					list, literal := ast.Unparen(n.Args[0]).(*ast.CompositeLit)
					if _, static := constantSQLString(info, n.Args[1]); literal && static {
						for _, elt := range list.Elts {
							if _, keyed := elt.(*ast.KeyValueExpr); keyed {
								return true
							}
						}
						scan.joins[n] = list
						scan.parts[n.Args[1]] = true
						parts = list.Elts
					}
				}
				for _, part := range parts {
					scan.parts[part] = true
				}
			}
			if expr, ok := node.(ast.Expr); ok {
				if source, ok := constantSQLString(info, expr); ok {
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
	// Sprintf and Join are resolved during the walk. A reference can
	// precede the assembled declaration, even in another file.
	type reference struct {
		node ast.Node
		name string
	}
	var pending []reference
	scan.check = func(node ast.Node, values templates, complete bool) {
		const dynamic = "dynamic SQL relation cannot be ruled out"
		if len(values) == 0 {
			report(node, dynamic)
		}
		for _, source := range values {
			fragment, err := archmap.InspectSQLTemplate(source, complete)
			if err != nil {
				report(node, dynamic+": "+err.Error())
			}
			for _, name := range fragment.CTEs {
				ctes[name] = true
			}
			var reads []string
			for i, relation := range slices.Concat(fragment.Reads, fragment.Targets) {
				name := archmap.SQLReadName(relation)
				_, table := registry.owners[name]
				_, view := registry.views[name]
				// Local aliases and CTEs can span multiple template fragments.
				// Unknown relations are rejected after all fragments are seen.
				if i < len(fragment.Reads) && (table || view) {
					reads = append(reads, relation)
				}
				if !table && !view && !registry.routines[name] && !ctes[relation] && !slices.Contains(fragment.Aliases, relation) {
					pending = append(pending, reference{node, relation})
				}
			}
			for _, call := range fragment.Functions {
				// PostgreSQL set-returning functions used by the predicates
				// have no migration entry and do not read application tables.
				switch strings.TrimPrefix(call, "pg_catalog.") {
				case "jsonb_array_elements", "jsonb_array_elements_text", "jsonb_each", "unnest":
					continue
				}
				if !registry.routines[archmap.SQLReadName(call)] {
					report(node, fmt.Sprintf("unknown relation %q", call))
				}
			}
			registry.recordReads(pkg.PkgPath, fragment.Reads)
			if registry.recordEffects != nil {
				calls, _ := archmap.SQLRoutineCalls(source, registry.routines)
				registry.recordEffects(node, archmap.RuntimeSQL{
					Reads: reads, Locks: fragment.Locks,
					Routines: append(calls, fragment.SequenceCalls...),
				})
			}
		}
	}
	for _, file := range pkg.Syntax {
		scan.frame().walk(file, nil, nil, true)
	}
	for _, ref := range pending {
		if !ctes[ref.name] {
			report(ref.node, fmt.Sprintf("unknown relation %q", ref.name))
		}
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
	switch {
	case fn.FullName() == "errors.New", fn.FullName() == "fmt.Errorf":
		return args
	case fn.Pkg().Path() == "log":
		switch fn.Name() {
		case "Print", "Printf", "Println", "Panic", "Panicf", "Panicln", "Fatal", "Fatalf", "Fatalln":
			return args
		case "Output":
			message = 1
		}
	case fn.Pkg().Path() == "log/slog", fn.Pkg().Path() == "github.com/go-kratos/kratos/v3/log":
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

// Trace reads back to their inputs. Cyclic assignments are diagnostic only
// if a message uses them and no ordinary read can reach them.
func (s *authzScanner) diagnosticNodes(pkg *packages.Package) map[ast.Node]bool {
	writes := make(map[ast.Node]types.Object)
	inputs := make(map[types.Object][]types.Object)
	skip := make(map[ast.Node]bool)
	left := make(map[ast.Node]bool)
	var messages, ordinary []types.Object
	for _, file := range pkg.Syntax {
		ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
			var targets, values []ast.Expr
			switch n := node.(type) {
			case *ast.FuncDecl:
				if !n.Name.IsExported() {
					writes[n] = s.info.Defs[n.Name]
				}
			case *ast.CallExpr:
				for _, arg := range diagnosticArgs(s.info, n) {
					skip[arg] = true
				}
			case *ast.Ident:
				obj := s.info.Uses[n]
				if left[n] || obj == nil || obj.Pkg() != pkg.Types {
					return true
				}
				for _, parent := range slices.Backward(append(stack, node)) {
					if skip[parent] {
						messages = append(messages, obj)
						return true
					}
					if dst := writes[parent]; dst != nil {
						inputs[dst] = append(inputs[dst], obj)
						return true
					}
				}
				ordinary = append(ordinary, obj)
			case *ast.ReturnStmt:
				// A bare return reads the innermost function's named results.
				if len(n.Results) != 0 {
					return true
				}
				for _, parent := range slices.Backward(stack) {
					var sig *types.Signature
					switch fn := parent.(type) {
					case *ast.FuncDecl:
						sig = s.info.Defs[fn.Name].(*types.Func).Signature()
					case *ast.FuncLit:
						sig = s.info.TypeOf(fn).(*types.Signature)
					default:
						continue
					}
					for result := range sig.Results().Variables() {
						ordinary = append(ordinary, result)
					}
					break
				}
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i, name := range n.Names {
						writes[n.Values[i]] = s.info.Defs[name]
					}
				}
			case *ast.AssignStmt:
				targets, values = n.Lhs, n.Rhs
			case *ast.RangeStmt:
				targets = []ast.Expr{n.Key, n.Value}
			case *ast.UnaryExpr:
				if v, _ := s.target(n.X); n.Op == token.AND && v != nil {
					s.uncertain[v] = true
					ordinary = append(ordinary, v)
				}
			}
			for i, target := range targets {
				v, field := s.target(target)
				if v == nil {
					continue
				}
				if !field {
					left[ast.Unparen(target)] = true
					if len(targets) == len(values) {
						writes[values[i]] = v
					}
				}
				s.lastWrite[v] = target.Pos()
				for _, parent := range slices.Backward(stack) {
					if closure, ok := parent.(*ast.FuncLit); ok && v.Pos() < closure.Pos() {
						s.uncertain[v] = true
						break
					}
				}
			}
			return true
		})
	}
	reachable := func(queue []types.Object) map[types.Object]bool {
		seen := make(map[types.Object]bool)
		for len(queue) > 0 {
			obj := queue[0]
			queue = queue[1:]
			if seen[obj] {
				continue
			}
			seen[obj] = true
			queue = append(queue, inputs[obj]...)
		}
		return seen
	}
	candidates := reachable(messages)
	for _, obj := range writes {
		// Keep unused builders and externally visible values in the scan.
		if !candidates[obj] || obj.Exported() && obj.Parent() == pkg.Types.Scope() {
			ordinary = append(ordinary, obj)
		}
	}
	live := reachable(ordinary)
	maps.Copy(skip, left)
	for node, obj := range writes {
		if !live[obj] {
			skip[node] = true
		}
	}
	return skip
}

// Keep distinct templates, including fragments such as " FROM ". The
// containing expression determines whether each choice is legal SQL.
func (left templates) union(right templates) templates {
	if len(left) == 0 || len(right) == 0 {
		return nil
	}
	if slices.Equal(left, right) {
		return left
	}
	choices := slices.Clone(left)
	for _, choice := range right {
		if !slices.Contains(choices, choice) {
			choices = append(choices, choice)
		}
	}
	return choices
}

type authzValues map[*types.Var]templates

func (values authzValues) merge(other authzValues) authzValues {
	if values == nil {
		return maps.Clone(other)
	}
	for v, choices := range values {
		values[v] = choices.union(other[v])
	}
	return values
}

// Keep one environment per invocation. Value variables hold their text
// field, so v.text += suffix observes the same preceding writes as s +=.
type authzFrame struct {
	*authzScanner
	values authzValues
	cache  map[ast.Expr]templates
}

func (s *authzScanner) frame() authzFrame {
	return authzFrame{s, make(map[*types.Var]templates), make(map[ast.Expr]templates)}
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
		params := slices.Collect(sig.Params().Variables())
		if recv := sig.Recv(); recv != nil {
			params = append([]*types.Var{recv}, params...)
		}
		for i, param := range params {
			switch {
			case i < len(args):
				f.values[param] = args[i]
			case isAuthzString(param.Type()):
				f.values[param] = templates{archmap.SQLTemplateOperand}
			case s.isValue(param.Type()):
				f.values[param] = templates{archmap.SQLTemplateScalar}
			}
		}
		for result := range sig.Results().Variables() {
			f.values[result] = templates{""}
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
	terminates := make(map[ast.Node]bool)
	breaks := make(map[ast.Node]authzValues)
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		if node != nil {
			if s.diagnostics[node] {
				return false
			}
			switch n := node.(type) {
			case *ast.IfStmt, *ast.SwitchStmt:
				stack = append(stack, node)
				f.branches(node, visit, terminates, breaks)
				stack = stack[:len(stack)-1]
				return false
			case *ast.FuncDecl:
				s.function(s.info.Defs[n.Name].(*types.Func), nil, true)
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

		// Assemble each outer string in its pre-assignment environment.
		node, stack = stack[len(stack)-1], stack[:len(stack)-1]
		if expr, ok := node.(ast.Expr); ok && root && !s.parts[expr] {
			if tv := s.info.Types[expr]; tv.IsValue() && isAuthzString(tv.Type) {
				s.check(expr, f.expr(expr), false)
			}
		}
		switch n := node.(type) {
		case *ast.BlockStmt:
			terminates[n] = len(n.List) > 0 && terminates[n.List[len(n.List)-1]]
		case *ast.CaseClause:
			terminates[n] = len(n.Body) > 0 && terminates[n.Body[len(n.Body)-1]]
		case *ast.BranchStmt:
			// A conditional break reaches the switch exit even if the
			// remainder of the case overwrites the variable or returns.
			if target := switchBreak(n, stack); target != nil {
				breaks[target] = breaks[target].merge(f.values)
				terminates[n] = true
			}
		case *ast.ExprStmt:
			if call, ok := ast.Unparen(n.X).(*ast.CallExpr); ok {
				id, _ := ast.Unparen(call.Fun).(*ast.Ident)
				terminates[n] = s.info.Uses[id] == types.Universe.Lookup("panic")
			}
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
				if n.Tok == token.ADD_ASSIGN && !s.diagnostics[n.Rhs[0]] {
					value = f.lookup(v).concat(value)
					if root && isAuthzString(s.info.TypeOf(lhs)) {
						s.check(lhs, value, false)
					}
				}
				if v != nil {
					// Other control structures still allow paths that skip
					// the write, e.g. a loop with no iterations.
					for _, parent := range stack {
						switch parent.(type) {
						case *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt, *ast.TypeSwitchStmt:
							if v.Pos() < parent.Pos() {
								value = f.values[v].union(value)
							}
						}
					}
					f.values[v] = value
				}
				if field && !f.followedByAppend(stack, n, v) {
					s.check(lhs, value, true)
				}
			}
		case *ast.UnaryExpr:
			if _, field := f.target(n.X); n.Op == token.AND && field {
				s.check(n, nil, true)
			}
		case *ast.CompositeLit:
			if text := s.valueText(n); text != nil {
				s.check(text, f.expr(text), true)
			}
		case *ast.ReturnStmt:
			terminates[n] = true
			for i := range sig.Results().Len() {
				result := sig.Results().At(i)
				stringExpr := len(n.Results) == sig.Results().Len() && isAuthzString(s.info.TypeOf(n.Results[i]))
				if !stringExpr && !isAuthzString(result.Type()) && !s.isValue(result.Type()) {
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
	}
	ast.Inspect(body, visit)
	if unknown {
		return nil
	}
	return results
}

func switchBreak(jump *ast.BranchStmt, stack []ast.Node) *ast.SwitchStmt {
	if jump.Tok != token.BREAK {
		return nil
	}
	for i, parent := range slices.Backward(stack) {
		if jump.Label != nil && i > 0 {
			label, _ := stack[i-1].(*ast.LabeledStmt)
			if label == nil || label.Label.Name != jump.Label.Name {
				continue
			}
		}
		switch n := parent.(type) {
		case *ast.SwitchStmt:
			return n
		case *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt, *ast.TypeSwitchStmt:
			return nil
		}
	}
	return nil
}

// The initializer runs once. Each arm then sees the same incoming bindings,
// and only arms that can reach the next statement contribute to its inputs.
func (f *authzFrame) branches(node ast.Node, visit func(ast.Node) bool, terminates map[ast.Node]bool, breaks map[ast.Node]authzValues) {
	var arms []ast.Node
	var exhaustive bool
	switch n := node.(type) {
	case *ast.IfStmt:
		if n.Init != nil {
			ast.Inspect(n.Init, visit)
		}
		ast.Inspect(n.Cond, visit)
		arms = append(arms, n.Body)
		if n.Else != nil {
			exhaustive = true
			arms = append(arms, n.Else)
		}
	case *ast.SwitchStmt:
		if n.Init != nil {
			ast.Inspect(n.Init, visit)
		}
		if n.Tag != nil {
			ast.Inspect(n.Tag, visit)
		}
		for _, clause := range n.Body.List {
			arms = append(arms, clause)
			if clause.(*ast.CaseClause).List == nil {
				exhaustive = true
			}
		}
	}
	before := f.values
	var after, carry authzValues
	if !exhaustive {
		after = maps.Clone(before)
	}
	for _, arm := range arms {
		f.values = maps.Clone(before)
		if carry != nil {
			f.values = f.values.merge(carry)
			carry = nil
		}
		ast.Inspect(arm, visit)
		if terminates[arm] {
			continue
		}
		if clause, ok := arm.(*ast.CaseClause); ok && len(clause.Body) > 0 {
			if jump, ok := clause.Body[len(clause.Body)-1].(*ast.BranchStmt); ok && jump.Tok == token.FALLTHROUGH {
				carry = f.values
				continue
			}
		}
		after = after.merge(f.values)
	}
	if exit := breaks[node]; exit != nil {
		after = after.merge(exit)
	}
	if after == nil {
		terminates[node] = true
		after = before
	}
	f.values = after
}

// String initializers have already been checked by the expression walk.
func (f authzFrame) assignment(exprs []ast.Expr, count int, root bool) []templates {
	rhs := make([]templates, count)
	for i, expr := range exprs {
		typ := f.info.TypeOf(expr)
		if f.diagnostics[expr] || len(exprs) != count || !isAuthzString(typ) && !f.isValue(typ) {
			continue
		}
		rhs[i] = f.expr(expr)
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
	if i := slices.Index(block.List, ast.Stmt(stmt)) + 1; i > 0 && i < len(block.List) {
		if next, ok := block.List[i].(*ast.AssignStmt); ok && next.Tok == token.ADD_ASSIGN {
			target, field := f.target(next.Lhs[0])
			return field && target == v
		}
	}
	return false
}

func (s *authzScanner) target(expr ast.Expr) (*types.Var, bool) {
	field := false
	if sel, ok := ast.Unparen(expr).(*ast.SelectorExpr); ok && s.text != nil && s.info.Uses[sel.Sel] == s.text {
		field, expr = true, sel.X
	}
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		v, _ := s.info.ObjectOf(id).(*types.Var)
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

// Reuse a checked expression for its assignment or return.
func (f authzFrame) expr(expr ast.Expr) templates {
	if value, ok := f.cache[expr]; ok {
		return value
	}
	value := f.resolve(expr)
	// Preserve a known empty substitution until we can see whether it is
	// the whole relation or only an optional part of an identifier.
	switch ast.Unparen(expr).(type) {
	case *ast.Ident, *ast.CallExpr:
		if slices.Contains(value, "") {
			value = slices.Clone(value)
			for i, candidate := range value {
				if candidate == "" {
					value[i] = archmap.SQLTemplateEmpty
				}
			}
		}
	}
	if len(value) == 0 {
		// Failed builders invalidate the assembled template. Opaque operands
		// (e.g. an index) are checked in their surrounding SQL position.
		switch ast.Unparen(expr).(type) {
		case *ast.CallExpr, *ast.BinaryExpr:
			if isAuthzString(f.info.TypeOf(expr)) {
				return nil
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
		if f.info.Types[e.Fun].IsType() {
			if len(e.Args) == 1 && isAuthzString(f.info.TypeOf(e.Args[0])) {
				return f.expr(e.Args[0])
			}
			return nil
		}
		fn := typeutil.StaticCallee(f.info, e)
		if fn == nil || fn.Pkg() == nil {
			return nil
		}
		switch {
		case f.joins[e] != nil:
			result, sep := templates{""}, f.expr(e.Args[1])
			for i, arg := range f.joins[e].Elts {
				if i != 0 {
					result = result.concat(sep)
				}
				result = result.concat(f.expr(arg))
			}
			return result
		case fn.FullName() == "fmt.Sprintf" && !e.Ellipsis.IsValid():
			return f.sprintf(e.Args)
		case fn.FullName() == "strconv.Itoa":
			return templates{archmap.SQLTemplateScalar}
		case fn.Pkg().Path() == authzSQLImport:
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
	used := make(map[int]bool)
	result, index := templates{""}, 1
	for {
		text, rest, found := strings.Cut(format, "%")
		result = result.concat(templates{text})
		if !found {
			if len(used) == len(args)-1 {
				return result
			}
			return nil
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
		used[index] = true
		result = result.concat(f.expr(args[index]))
		index++
		format = rest[1:]
	}
}
