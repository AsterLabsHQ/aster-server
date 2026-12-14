package archguard

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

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

// A whole-value address permits an opaque write (for example, decoding JSON).
// Keep named types and type parameters in seen, including recursive pointers.
func (jobs serviceJobTypes) containsJob(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	switch layout := t.Underlying().(type) {
	case *types.Struct:
		if jobs.field(layout) != "" || sameJobLayout(layout, jobs.task) {
			return true
		}
		for field := range layout.Fields() {
			// media.task stores a private handle returned by Store.ClaimTx.
			if field.Name() == "lease" && jobs.mediaTask == t && jobs.lease != nil {
				if p, ok := types.Unalias(field.Type()).(*types.Pointer); ok && types.Unalias(p.Elem()) == jobs.lease {
					continue
				}
			}
			if jobs.containsJob(field.Type(), seen) {
				return true
			}
		}
	case *types.Pointer:
		return jobs.containsJob(layout.Elem(), seen)
	case *types.Array:
		return jobs.containsJob(layout.Elem(), seen)
	case *types.Slice:
		return jobs.containsJob(layout.Elem(), seen)
	case *types.Map:
		return jobs.containsJob(layout.Key(), seen) || jobs.containsJob(layout.Elem(), seen)
	}
	return false
}

// Record only the parameters that reach an address operation. Iterate over
// generic declarations so wrappers calling other generic functions also count,
// regardless of file or package order.
func (jobs *serviceJobTypes) indexGenericAddresses(loaded []*packages.Package) {
	jobs.addressed = make(map[*types.TypeParam]bool)
	generic := make(map[*ast.FuncDecl]*types.Info)
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				sig := pkg.TypesInfo.Defs[fn.Name].(*types.Func).Signature()
				if sig.TypeParams().Len() != 0 || sig.RecvTypeParams().Len() != 0 {
					generic[fn] = pkg.TypesInfo
				}
			}
		}
	}
	for before := -1; before != len(jobs.addressed); {
		before = len(jobs.addressed)
		for fn, info := range generic {
			jobs.recordAddressedParams(info, fn)
		}
	}
}

func (jobs serviceJobTypes) recordAddressedParams(info *types.Info, fn *ast.FuncDecl) {
	seen := make(map[types.Type]bool)
	for n := range ast.Preorder(fn.Body) {
		for _, t := range jobs.jobAddressTargets(info, n) {
			jobs.containsJob(t, seen)
		}
	}
	for t := range seen {
		if param, ok := t.(*types.TypeParam); ok {
			jobs.addressed[param] = true
		}
	}
}

func (jobs serviceJobTypes) addressedArgs(params *types.TypeParamList, args *types.TypeList) []types.Type {
	var targets []types.Type
	for i := range params.Len() {
		if jobs.addressed[params.At(i)] {
			targets = append(targets, args.At(i))
		}
	}
	return targets
}

func (jobs serviceJobTypes) jobAddressTargets(info *types.Info, node ast.Node) []types.Type {
	switch n := node.(type) {
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			return []types.Type{info.TypeOf(n.X)}
		}
	case *ast.CompositeLit:
		// A literal such as []*Key{{}} elides the element's &Key.
		if p, ok := info.TypeOf(n).Underlying().(*types.Pointer); ok {
			return []types.Type{p.Elem()}
		}
	case *ast.CallExpr:
		if typeutil.Callee(info, n) == types.Universe.Lookup("new") {
			return []types.Type{info.TypeOf(n.Args[0])} // new(T) or new(value)
		}
	case *ast.SelectorExpr:
		sel := info.Selections[n]
		if sel == nil || sel.Kind() == types.FieldVal {
			break
		}
		method := sel.Obj().(*types.Func)
		receiver := types.Unalias(method.Signature().Recv().Type())
		var targets []types.Type
		if params := method.Origin().Signature().RecvTypeParams(); params.Len() > 0 {
			targets = jobs.addressedArgs(params, unwrapNamedType(receiver).TypeArgs())
		}
		// The last embedded field is the effective receiver. Only a value
		// receiver expression needs an implicit & for a pointer method.
		if _, pointer := receiver.(*types.Pointer); pointer && sel.Kind() == types.MethodVal {
			recv := jobFieldOwner(sel)
			if _, pointer := recv.Underlying().(*types.Pointer); !pointer && !jobs.controlledMethod(method) {
				targets = append(targets, recv)
			}
		}
		return targets
	case *ast.Ident:
		instance, ok := info.Instances[n]
		if !ok {
			break
		}
		if fn, ok := info.Uses[n].(*types.Func); ok {
			return jobs.addressedArgs(fn.Signature().TypeParams(), instance.TypeArgs)
		}
	}
	return nil
}

func (jobs serviceJobTypes) controlledMethod(fn *types.Func) bool {
	switch qualifiedType(fn.Signature().Recv().Type()) {
	case jobs.files + ".task":
		switch fn.Name() {
		case "jobKey", "schedule", "claim", "renew", "perform", "finish":
			return true
		}
	case strings.TrimSuffix(jobs.leases, "/jobs") + "/agent.attemptLock":
		switch fn.Name() {
		case "status", "lossReason", "recordIssue":
			return true
		}
	}
	return false
}

func (jobs serviceJobTypes) invalidJobUse(info *types.Info, node ast.Node, stack []ast.Node) string {
	if call, ok := node.(*ast.CallExpr); ok {
		if callee, ok := typeutil.Callee(info, call).(*types.Func); ok {
			return jobs.zeroJobArgument(info, call, callee)
		}
	}
	for _, target := range jobs.jobAddressTargets(info, node) {
		if !jobs.containsJob(target, make(map[types.Type]bool)) {
			continue
		}
		if addr, ok := node.(*ast.UnaryExpr); ok && jobs.leaseHandle(info, addr, stack) {
			continue
		}
		return "address of protected job layout is forbidden: " + target.String()
	}
	return ""
}

func jobMethod(fn *types.Func, receiver string) bool {
	return fn != nil && fn.Signature().Recv() != nil && qualifiedType(fn.Signature().Recv().Type()) == receiver
}

func (jobs serviceJobTypes) leaseHandle(info *types.Info, addr *ast.UnaryExpr, stack []ast.Node) bool {
	target, ok := types.Unalias(info.TypeOf(addr.X)).(*types.Named)
	if !ok || target.Obj().Parent() != target.Obj().Pkg().Scope() {
		return false // Exclude local names and pointers such as &leasePtr.
	}
	// Store.claim returns the handle it created and passes it to timedLeaseArgs.
	// Agent workers pass that same handle type to Store for lifecycle operations.
	agent := strings.TrimSuffix(jobs.leases, "/jobs") + "/agent"
	decl, _ := stack[1].(*ast.FuncDecl) // file, top-level declaration, ...
	var owner *types.Func
	if decl != nil {
		owner, _ = info.Defs[decl.Name].(*types.Func)
	}
	switch {
	case target == jobs.lease:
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
	case qualifiedType(target) == agent+".attemptLock":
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
			id, _ := stmt.Lhs[0].(*ast.Ident)
			if _, literal := ast.Unparen(addr.X).(*ast.CompositeLit); !literal || id == nil {
				return false
			}
			return returnsAttempt(info, decl, info.Defs[id])
		case "controlAttempt":
			// Service.controlAttempt passes a copy to op inside a savepoint so
			// a lost lease can roll back without changing the original attempt.
			next, _ := ast.Unparen(addr.X).(*ast.Ident)
			call, _ := stack[len(stack)-1].(*ast.CallExpr)
			if next == nil || call == nil || len(call.Args) != 2 || call.Args[1] != addr {
				return false
			}
			callback := typeutil.Callee(info, call)
			params := owner.Signature().Params()
			for i := range params.Len() {
				if params.At(i) == callback {
					return attemptCopy(info, decl, info.Uses[next], agent)
				}
			}
		}
	}
	return false
}

func returnsAttempt(info *types.Info, decl *ast.FuncDecl, local types.Object) bool {
	var returned bool
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) > 0 {
				id, _ := ast.Unparen(n.Results[0]).(*ast.Ident)
				returned = returned || id != nil && info.Uses[id] == local
			}
		}
		return !returned
	})
	return returned
}

// Match the copy of the first result of Service.lockAttempt by object,
// including when controlAttempt performs the operation inside a closure.
func attemptCopy(info *types.Info, decl *ast.FuncDecl, copyVar types.Object, agent string) bool {
	locked := make(map[types.Object]bool)
	for node := range ast.Preorder(decl.Body) {
		stmt, ok := node.(*ast.AssignStmt)
		if !ok || stmt.Tok != token.DEFINE || len(stmt.Rhs) != 1 {
			continue
		}
		id, ok := stmt.Lhs[0].(*ast.Ident)
		if !ok {
			continue
		}
		switch rhs := ast.Unparen(stmt.Rhs[0]).(type) {
		case *ast.CallExpr:
			fn := typeutil.StaticCallee(info, rhs)
			if jobMethod(fn, agent+".Service") && fn.Name() == "lockAttempt" {
				locked[info.Defs[id]] = true
			}
		case *ast.StarExpr:
			src, ok := ast.Unparen(rhs.X).(*ast.Ident)
			if info.Defs[id] == copyVar {
				return ok && locked[info.Uses[src]]
			}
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
