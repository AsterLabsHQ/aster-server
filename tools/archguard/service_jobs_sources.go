package archguard

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

// Omitted fields are zero too. Empty slices and maps, unlike nil, are
// initialized values. Only structs and arrays can be zero composite literals.
func zeroJobValue(info *types.Info, expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if lit, ok := expr.(*ast.CompositeLit); ok {
		switch info.TypeOf(lit).Underlying().(type) {
		case *types.Struct, *types.Array:
			for _, elt := range lit.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					elt = kv.Value
				}
				if !zeroJobValue(info, elt) {
					return false
				}
			}
			return true
		}
		return false
	}
	tv := info.Types[expr]
	if tv.Value == nil {
		return tv.IsNil()
	}
	switch tv.Value.Kind() {
	case constant.Bool:
		return !constant.BoolVal(tv.Value)
	case constant.String:
		return constant.StringVal(tv.Value) == ""
	default:
		return constant.Sign(tv.Value) == 0
	}
}

// Collect writes before checking uses so package variables, shadows and
// captured writes are handled by object identity. An empty list denotes a
// declaration without an initializer. A nil entry denotes an opaque write.
type jobSources map[types.Object][]ast.Expr

func jobObject(info *types.Info, expr ast.Expr) types.Object {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return info.ObjectOf(e)
	case *ast.SelectorExpr:
		return info.ObjectOf(e.Sel)
	case *ast.IndexExpr:
		return jobObject(info, e.X)
	case *ast.StarExpr:
		return jobObject(info, e.X)
	}
	return nil
}

func jobListElement(t types.Type) types.Type {
	switch list := t.Underlying().(type) {
	case *types.Slice:
		return list.Elem()
	case *types.Array:
		return list.Elem()
	}
	return nil
}

func (jobs serviceJobTypes) jobSources(pkg *packages.Package) jobSources {
	info := pkg.TypesInfo
	sources := make(jobSources)
	record := func(dst ast.Expr, values []ast.Expr, i, count int) {
		if dst == nil {
			return
		}
		t := info.TypeOf(dst)
		if t == nil {
			return
		}
		elem := jobListElement(t)
		if elem != nil {
			t = elem
		}
		if jobs.field(t) == "" && !sameJobLayout(t, jobs.task) {
			return
		}
		obj := jobObject(info, dst)
		if obj == nil {
			return
		}
		if count > 0 && len(values) == 0 {
			if _, exists := sources[obj]; !exists {
				sources[obj] = nil
			}
			return
		}
		var value ast.Expr
		if count > 0 && (count == len(values) || elem != nil && len(values) == 1 && i == 0) {
			value = values[i]
		}
		sources[obj] = append(sources[obj], value)
	}
	for _, file := range pkg.Syntax {
		for node := range ast.Preorder(file) {
			switch n := node.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					record(name, n.Values, i, len(n.Names))
				}
			case *ast.AssignStmt:
				for i, dst := range n.Lhs {
					record(dst, n.Rhs, i, len(n.Lhs))
				}
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					record(n.Key, nil, 0, 0)
					record(n.Value, nil, 0, 0)
				} else if jobListElement(info.TypeOf(n.X)) != nil {
					record(n.Value, []ast.Expr{n.X}, 0, 1)
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					record(n.X, nil, 0, 0)
					// collectFileQueues independently verifies that every
					// &task.queue is the candidate Scan's fifth argument.
					if field, ok := ast.Unparen(n.X).(*ast.SelectorExpr); ok && field.Sel.Name == "queue" && sameJobLayout(info.TypeOf(field.X), jobs.task) {
						record(field.X, []ast.Expr{n}, 0, 1)
					}
				}
			}
		}
	}
	return sources
}

func (jobs serviceJobTypes) invalidJobInput(info *types.Info, call *ast.CallExpr, sources jobSources) string {
	fn := typeutil.Callee(info, call)
	if fn == nil {
		return ""
	}
	name := fn.Name()
	// A method value (claim := store.Claim) loses the method's name.
	// Check indirect calls by their protected parameter types instead.
	if _, indirect := fn.(*types.Var); indirect {
		name = ""
		sig, ok := fn.Type().Underlying().(*types.Signature)
		if !ok {
			return ""
		}
		for param := range sig.Params().Variables() {
			t := param.Type()
			if _, pointer := t.Underlying().(*types.Pointer); pointer {
				// A decoder can take *Key without consuming it as a lease.
				continue
			}
			if sameJobLayout(t, jobs.key) {
				name = "Claim"
			} else if sameJobLayout(t, jobs.queue) || sameJobLayout(jobListElement(t), jobs.queue) {
				name = "Start"
			}
		}
	}
	switch name {
	case "jobKey":
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sameJobLayout(info.TypeOf(sel.X), jobs.task) {
			recv := sel.X
			if info.Selections[sel].Kind() == types.MethodExpr {
				recv = call.Args[0]
			}
			if !jobs.validJobValue(info, recv, sources, false) {
				return "file task"
			}
		}
	case "Claim", "ClaimTx", "SettleTx":
		for _, arg := range call.Args {
			if sameJobLayout(info.TypeOf(arg), jobs.key) && !jobs.validJobValue(info, arg, sources, false) {
				return "lease queue"
			}
		}
	case "Start", "RunQueues":
		for _, arg := range call.Args {
			t := info.TypeOf(arg)
			if (sameJobLayout(t, jobs.queue) || sameJobLayout(jobListElement(t), jobs.queue)) && !jobs.validJobValue(info, arg, sources, false) {
				return "jobrunner"
			}
		}
	}
	return ""
}

func (jobs serviceJobTypes) validJobValue(info *types.Info, expr ast.Expr, sources jobSources, assigned bool) bool {
	if expr == nil {
		return false
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.CompositeLit:
		if jobListElement(info.TypeOf(e)) == nil {
			return !zeroJobValue(info, e)
		}
		if a, ok := info.TypeOf(e).Underlying().(*types.Array); ok && int64(len(e.Elts)) != a.Len() {
			return false
		}
		for _, elt := range e.Elts {
			if _, keyed := elt.(*ast.KeyValueExpr); keyed || !jobs.validJobValue(info, elt, sources, false) {
				return false
			}
		}
		return true
	case *ast.UnaryExpr:
		if field, ok := ast.Unparen(e.X).(*ast.SelectorExpr); ok && field.Sel.Name == "queue" && sameJobLayout(info.TypeOf(field.X), jobs.task) {
			return e.Op == token.AND
		}
		return e.Op == token.AND && jobs.validJobValue(info, e.X, sources, assigned)
	case *ast.CallExpr:
		if info.Types[e.Fun].IsType() {
			return jobs.validJobValue(info, e.Args[0], sources, false)
		}
		t := info.TypeOf(e)
		if tuple, ok := t.(*types.Tuple); ok {
			t = tuple.At(0).Type()
		}
		// Queue-list providers assemble their own checked Queue literals.
		// A single Queue result is still an opaque whole-value assignment.
		if jobListElement(t) != nil {
			switch typeutil.Callee(info, e) {
			case types.Universe.Lookup("make"):
				return zeroJobValue(info, e.Args[1])
			case types.Universe.Lookup("append"):
				for _, arg := range e.Args {
					if !jobs.validJobValue(info, arg, sources, false) {
						return false
					}
				}
			}
			return true
		}
		fn := typeutil.StaticCallee(info, e)
		return fn != nil && (jobArgument(fn, jobs.runner, jobs.leases) >= 0 || !assigned && jobs.constructors[fn])
	case *ast.IndexExpr:
		return jobs.validJobValue(info, e.X, sources, false)
	case *ast.Ident, *ast.SelectorExpr, *ast.StarExpr:
		list := jobListElement(info.TypeOf(e)) != nil
		if assigned && !list {
			return false
		}
		obj := jobObject(info, e)
		writes, tracked := sources[obj]
		if !tracked {
			// Unmodified pass-through parameters and scanned candidates.
			return true
		}
		// The outer walk already checks every write. In particular, do not
		// recursively replay the entire prefix for each append(qs, q).
		sources[obj] = nil
		defer func() { sources[obj] = writes }()
		_, known := info.TypeOf(e).Underlying().(*types.Slice) // A nil slice contributes no elements.
		for _, write := range writes {
			// Captured or repeated writes can precede a lexically earlier
			// use. Validate all of them, but only count an unconditional
			// preceding write as evidence of initialization.
			if !jobs.validJobValue(info, write, sources, true) {
				return false
			}
			scope := obj.Parent()
			if scope == nil || scope == obj.Pkg().Scope() || write.End() <= e.Pos() && scope.Innermost(write.Pos()) == scope {
				known = true
			}
		}
		return known
	}
	return false
}
