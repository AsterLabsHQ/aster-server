package archguard

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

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

// A whole-value address permits an opaque write (for example, decoding JSON).
// Do not follow pointers. A fresh visited set per root handles recursive lists
// and maps without caching partial results from a cycle.
func (jobs serviceJobTypes) containsJob(t types.Type, seen map[types.Type]bool) bool {
	t = t.Underlying()
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t := t.(type) {
	case *types.Struct:
		if jobs.field(t) != "" || sameJobLayout(t, jobs.task) {
			return true
		}
		for field := range t.Fields() {
			if jobs.containsJob(field.Type(), seen) {
				return true
			}
		}
	case *types.Array:
		return jobs.containsJob(t.Elem(), seen)
	case *types.Slice:
		return jobs.containsJob(t.Elem(), seen)
	case *types.Map:
		return jobs.containsJob(t.Key(), seen) || jobs.containsJob(t.Elem(), seen)
	}
	return false
}

func (jobs serviceJobTypes) invalidJobUse(info *types.Info, node ast.Node, stack []ast.Node) string {
	var target types.Type
	switch n := node.(type) {
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			target = info.TypeOf(n.X)
		}
	case *ast.CompositeLit:
		// A literal such as []*Key{{}} elides the element's &Key.
		if p, ok := info.TypeOf(n).Underlying().(*types.Pointer); ok {
			target = p.Elem()
		}
	case *ast.CallExpr:
		fn := typeutil.Callee(info, n)
		if callee, ok := fn.(*types.Func); ok {
			return jobs.zeroJobArgument(info, n, callee)
		}
		if fn == types.Universe.Lookup("new") {
			target = info.TypeOf(n.Args[0]) // new(T) or new(value)
		}
	default:
		return ""
	}
	if target == nil || !jobs.containsJob(target, make(map[types.Type]bool)) {
		return ""
	}
	if addr, ok := node.(*ast.UnaryExpr); ok && jobs.leaseHandle(info, addr, stack) {
		return ""
	}
	return "address of protected job layout is forbidden: " + target.String()
}

func jobMethod(fn *types.Func, receiver string) bool {
	return fn != nil && fn.Signature().Recv() != nil && qualifiedType(fn.Signature().Recv().Type()) == receiver
}

func (jobs serviceJobTypes) leaseHandle(info *types.Info, addr *ast.UnaryExpr, stack []ast.Node) bool {
	// Store.claim returns the handle it created and passes it to timedLeaseArgs.
	// Agent workers pass that same handle type to Store for lifecycle operations.
	agent := strings.TrimSuffix(jobs.leases, "/jobs") + "/agent"
	decl, _ := stack[1].(*ast.FuncDecl) // file, top-level declaration, ...
	var owner *types.Func
	if decl != nil {
		owner, _ = info.Defs[decl.Name].(*types.Func)
	}
	switch qualifiedType(info.TypeOf(addr.X)) {
	case jobs.leases + ".Lease":
		switch parent := stack[len(stack)-1].(type) {
		case *ast.ReturnStmt:
			return jobMethod(owner, jobs.leases+".Store") && owner.Name() == "claim"
		case *ast.CallExpr:
			fn := typeutil.StaticCallee(info, parent)
			if jobMethod(fn, jobs.leases+".Store") {
				switch fn.Name() {
				case "timedLeaseArgs", "Fence", "RenewTx", "Complete", "RetireTx":
					return true
				}
			}
		}
	case agent + ".attemptLock":
		if !jobMethod(owner, agent+".Service") {
			return false
		}
		switch owner.Name() {
		case "lockAttempt":
			// Service.lockAttempt initializes the embedded lease key with runLeaseKey.
			stmt, _ := stack[len(stack)-1].(*ast.AssignStmt)
			if stmt == nil || stmt.Tok != token.DEFINE || len(stmt.Lhs) != 1 || stmt.Rhs[0] != addr {
				return false
			}
			a, _ := stmt.Lhs[0].(*ast.Ident)
			_, literal := ast.Unparen(addr.X).(*ast.CompositeLit)
			return a != nil && a.Name == "a" && literal
		case "controlAttempt":
			// Service.controlAttempt passes a copy to op inside a savepoint so
			// a lost lease can roll back without changing the original attempt.
			next, _ := ast.Unparen(addr.X).(*ast.Ident)
			call, _ := stack[len(stack)-1].(*ast.CallExpr)
			params := owner.Signature().Params()
			return next != nil && next.Name == "next" && call != nil && len(call.Args) == 2 && call.Args[1] == addr &&
				params.Len() == 4 && typeutil.Callee(info, call) == params.At(3)
		}
	}
	return false
}

// Only reject a zero literal supplied directly. Store.claim rejects empty
// queues at runtime, and copying a zero value cannot introduce a queue name.
func (jobs serviceJobTypes) zeroJobArgument(info *types.Info, call *ast.CallExpr, fn *types.Func) string {
	if fn.Pkg() == nil {
		return ""
	}
	var layout types.Type
	var reason string
	pkg, name := fn.Pkg().Path(), fn.Name()
	switch {
	case pkg == jobs.leases && (name == "Claim" || name == "ClaimTx" || name == "SettleTx"):
		layout, reason = jobs.key, "unresolved lease queue name at execution"
	case pkg == jobs.runner && name == "Start",
		name == "RunQueues" && pkg == strings.TrimSuffix(jobs.runner, "/pkg/jobrunner")+"/internal/server/worker":
		layout, reason = jobs.queue, "unresolved jobrunner name at execution"
	default:
		return ""
	}
	for _, arg := range call.Args {
		if lit, ok := ast.Unparen(arg).(*ast.CompositeLit); ok && sameJobLayout(info.TypeOf(lit), layout) && zeroJobValue(info, lit) {
			return reason
		}
	}
	return ""
}
