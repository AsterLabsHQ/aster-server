package archguard

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

type serviceJobTypes struct {
	runner, leases, files string
	queue, key, task      types.Type
	constructors          map[*types.Func]bool
}

// Definitions change the named type and Go conversions can also change
// struct tags. Compare layouts from the same packages.Load call.
func sameJobLayout(t, layout types.Type) bool {
	if layout == nil || t == nil {
		return false
	}
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	return types.IdenticalIgnoreTags(t.Underlying(), layout.Underlying())
}

func (jobs serviceJobTypes) field(t types.Type) string {
	switch {
	case sameJobLayout(t, jobs.queue):
		return "Name"
	case sameJobLayout(t, jobs.key):
		return "Queue"
	}
	return ""
}

func (jobs serviceJobTypes) isJobPointer(t types.Type) bool {
	_, pointer := t.Underlying().(*types.Pointer)
	return pointer && (jobs.field(t) != "" || sameJobLayout(t, jobs.task))
}

func checkServiceJobs(root, module string, loaded []*packages.Package, jobs map[string]string) error {
	kinds := serviceJobTypes{runner: module + "/pkg/jobrunner", leases: module + "/internal/data/jobs", files: module + "/internal/data/files"}
	for _, pkg := range loaded {
		switch pkg.PkgPath {
		case kinds.runner:
			if obj := pkg.Types.Scope().Lookup("Queue"); obj != nil {
				kinds.queue = obj.Type()
			}
		case kinds.leases:
			if obj := pkg.Types.Scope().Lookup("Key"); obj != nil {
				kinds.key = obj.Type()
			}
		case kinds.files:
			if obj := pkg.Types.Scope().Lookup("task"); obj != nil {
				kinds.task = obj.Type()
			}
		}
	}
	found := make(map[string]string)
	kinds.constructors = make(map[*types.Func]bool)
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil || len(fn.Body.List) != 1 {
					continue
				}
				// A direct call returning a single checked literal is equivalent
				// to that literal at a sink, even across package boundaries.
				ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
				if ok && len(ret.Results) == 1 {
					lit, ok := ast.Unparen(ret.Results[0]).(*ast.CompositeLit)
					if ok && kinds.field(pkg.TypesInfo.TypeOf(lit)) != "" && !zeroJobValue(pkg.TypesInfo, lit) {
						kinds.constructors[pkg.TypesInfo.Defs[fn.Name].(*types.Func)] = true
					}
				}
			}
		}
	}
	for _, pkg := range loaded {
		if packageBelow(pkg.PkgPath, module+"/test") {
			continue
		}
		sources := kinds.jobSources(pkg)
		for _, file := range pkg.Syntax {
			if err := collectServiceJobs(root, pkg, file, kinds, sources, found); err != nil {
				return err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, ok := jobs[name]; !ok {
			return fmt.Errorf("unregistered %s %q", found[name], name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(jobs)) {
		if _, ok := found[name]; !ok {
			return fmt.Errorf("registered unknown job or lease queue %q", name)
		}
	}
	return nil
}

// The parameter is accounted for at every call site. Only direct calls
// are allowed, including calls through parenthesized function names.
func jobArgument(fn *types.Func, runner, leases string) int {
	if fn.Pkg() == nil || fn.Signature().Recv() != nil {
		return -1
	}
	switch {
	case fn.Name() == "Periodic" && fn.Pkg().Path() == runner:
		return 0
	case fn.Name() == "scanAutomationJob" && fn.Pkg().Path() == strings.TrimSuffix(leases, "/jobs")+"/automation":
		return 2
	}
	return -1
}

// Follow embedded fields to the struct that declares the selected field.
func jobFieldOwner(sel *types.Selection) types.Type {
	t := sel.Recv()
	for _, index := range sel.Index()[:len(sel.Index())-1] {
		if ptr, ok := t.Underlying().(*types.Pointer); ok {
			t = ptr.Elem()
		}
		t = t.Underlying().(*types.Struct).Field(index).Type()
	}
	return t
}

// File workers construct one Queue per element of a literal string slice.
// Track the range variable by identity and reject reassignment or escape.
func serviceJobRanges(pkg *packages.Package, file *ast.File, kinds serviceJobTypes) (map[types.Object][]ast.Expr, error) {
	info := pkg.TypesInfo
	ranges := make(map[types.Object][]ast.Expr)
	for node := range ast.Preorder(file) {
		var targets []ast.Expr
		switch stmt := node.(type) {
		case *ast.FuncDecl:
			fn := info.Defs[stmt.Name].(*types.Func)
			if i := jobArgument(fn, kinds.runner, kinds.leases); i >= 0 && i < fn.Signature().Params().Len() {
				// An empty list marks a parameter checked at the caller.
				ranges[fn.Signature().Params().At(i)] = nil
			}
		case *ast.AssignStmt:
			targets = stmt.Lhs
		case *ast.RangeStmt:
			if stmt.Tok == token.ASSIGN {
				targets = []ast.Expr{stmt.Key, stmt.Value}
			} else if id, ok := stmt.Value.(*ast.Ident); ok {
				if list, ok := ast.Unparen(stmt.X).(*ast.CompositeLit); ok && len(list.Elts) != 0 {
					// Sparse arrays yield implicit empty queue names. Keyed
					// elements are rejected by the constant check below.
					switch t := info.TypeOf(list).Underlying().(type) {
					case *types.Slice:
						ranges[info.Defs[id]] = list.Elts
					case *types.Array:
						if t.Len() == int64(len(list.Elts)) {
							ranges[info.Defs[id]] = list.Elts
						}
					}
				}
			}
		case *ast.UnaryExpr:
			if stmt.Op == token.AND {
				targets = []ast.Expr{stmt.X}
			}
		}
		for _, target := range targets {
			switch expr := ast.Unparen(target).(type) {
			case *ast.Ident:
				delete(ranges, info.Uses[expr])
			case *ast.SelectorExpr:
				sel := info.Selections[expr]
				if sel == nil || sel.Kind() != types.FieldVal || kinds.field(jobFieldOwner(sel)) != expr.Sel.Name {
					continue
				}
				if expr.Sel.Name == "Name" {
					return nil, fmt.Errorf("%s: jobrunner.Queue.Name must be set at construction", pkg.Fset.Position(expr.Pos()))
				}
				return nil, fmt.Errorf("%s: jobs.Key.Queue must be set at construction", pkg.Fset.Position(expr.Pos()))
			}
		}
	}
	return ranges, nil
}

// Every value conversion must have a checked layout and lead to a checked
// literal. Unknown parameters and mutable locals cannot prove this.
func (jobs serviceJobTypes) knownSource(expr ast.Expr, field string, locals sqlExpressions) bool {
	for {
		expr = ast.Unparen(expr)
		if jobs.field(locals.info.TypeOf(expr)) != field {
			return false
		}
		switch e := expr.(type) {
		case *ast.CompositeLit:
			return true
		case *ast.CallExpr:
			if !locals.info.Types[e.Fun].IsType() || len(e.Args) != 1 {
				return false
			}
			expr = e.Args[0]
		case *ast.Ident:
			v, ok := locals.info.Uses[e].(*types.Var)
			if !ok || locals.values[v] == nil {
				return false
			}
			expr = locals.values[v]
		default:
			return false
		}
	}
}

func collectServiceJobs(root string, pkg *packages.Package, file *ast.File, kinds serviceJobTypes, sources jobSources, found map[string]string) error {
	ranges, err := serviceJobRanges(pkg, file, kinds)
	if err != nil {
		return err
	}
	info := pkg.TypesInfo
	var locals sqlExpressions
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		if err != nil {
			return false
		}
		var name ast.Expr
		lease := false
		switch node := node.(type) {
		case *ast.CallExpr:
			if !info.Types[node.Fun].IsType() {
				if reason := kinds.invalidJobInput(info, node, sources); reason != "" {
					err = fmt.Errorf("%s: unresolved %s name at execution", sqlCallLocation(root, pkg, node), reason)
					return false
				}
				return true
			}
			// A pointer conversion can alias mutable storage even when the
			// initializer is known. Untyped nil has no storage to alias.
			arg := info.Types[node.Args[0]]
			if arg.IsNil() {
				return true
			}
			if kinds.isJobPointer(arg.Type) || kinds.isJobPointer(info.TypeOf(node)) {
				err = fmt.Errorf("%s: pointer conversion to or from a jobrunner.Queue, jobs.Key or files.task layout is forbidden", sqlCallLocation(root, pkg, node))
				return false
			}
			field := kinds.field(info.TypeOf(node))
			if field == "" {
				return true
			}
			if locals.info == nil {
				locals = localSQLExpressions(pkg.Types, info, file)
			}
			if kinds.knownSource(node.Args[0], field, locals) {
				return true
			}
			lease = field == "Queue"
		case *ast.CompositeLit:
			// Both structs put the queue name first in unkeyed literals.
			fieldName := kinds.field(info.TypeOf(node))
			if fieldName == "" || zeroJobValue(info, node) {
				return true
			}
			lease = fieldName == "Queue"
			for _, elt := range node.Elts {
				field, keyed := elt.(*ast.KeyValueExpr)
				if !keyed {
					name = elt
					break
				}
				if key, ok := field.Key.(*ast.Ident); ok && key.Name == fieldName {
					name = field.Value
					break
				}
			}
		case *ast.Ident:
			fn, ok := info.Uses[node].(*types.Func)
			if !ok {
				return true
			}
			index := jobArgument(fn, kinds.runner, kinds.leases)
			if index < 0 {
				return true
			}
			lease = index == 2
			// Reject indirect calls through a saved function value.
			var callee ast.Expr = node
			for _, parent := range slices.Backward(stack) {
				switch parent := parent.(type) {
				case *ast.SelectorExpr:
					callee = parent
					continue
				case *ast.ParenExpr:
					continue
				case *ast.CallExpr:
					if ast.Unparen(parent.Fun) == callee && len(parent.Args) > index {
						name = parent.Args[index]
					}
				}
				break
			}
		default:
			return true
		}
		values := []ast.Expr{name}
		if id, ok := ast.Unparen(name).(*ast.Ident); ok {
			if names, ok := ranges[info.Uses[id]]; ok {
				values = names
			}
		}
		if lease && pkg.PkgPath == kinds.files && fileJobKey(info, stack, name, kinds.task) {
			err = collectFileQueues(pkg, kinds.task, found)
			return err == nil
		}
		for _, expr := range values {
			value, ok := constantSQLString(info, expr)
			if !ok || strings.TrimSpace(value) == "" {
				source := "jobrunner"
				if lease {
					source = "lease queue"
				}
				err = fmt.Errorf("%s: unresolved %s name", sqlCallLocation(root, pkg, node), source)
				return false
			}
			if !lease {
				found[value] = "jobrunner job"
			} else if found[value] == "" {
				found[value] = "lease queue"
			}
		}
		return true
	})
	return err
}

func fileJobKey(info *types.Info, stack []ast.Node, expr ast.Expr, task types.Type) bool {
	name, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || name.Sel.Name != "queue" || !sameJobLayout(info.TypeOf(name.X), task) {
		return false
	}
	for _, parent := range slices.Backward(stack) {
		fn, ok := parent.(*ast.FuncDecl)
		if !ok {
			continue
		}
		// Layout equivalence extends the mutation checks, not the exception
		// for the method that consumes the worker's candidate scan.
		method := info.Defs[fn.Name].(*types.Func)
		jobKey, _, _ := types.LookupFieldOrMethod(task, true, method.Pkg(), "jobKey")
		id, ok := ast.Unparen(name.X).(*ast.Ident)
		return ok && method == jobKey && info.Uses[id] == method.Signature().Recv()
	}
	return false
}

// task.queue comes from the fifth column of the worker's candidate query.
// Accept only direct scans and the current literal CASE shape. Reassignments,
// address escapes and a change in projection require explicit review.
func collectFileQueues(pkg *packages.Package, task types.Type, found map[string]string) error {
	info := pkg.TypesInfo
	isQueue := func(expr ast.Expr) bool {
		field, ok := ast.Unparen(expr).(*ast.SelectorExpr)
		if !ok || field.Sel.Name != "queue" {
			return false
		}
		sel := info.Selections[field]
		return sel != nil && sel.Kind() == types.FieldVal && sameJobLayout(jobFieldOwner(sel), task)
	}
	unresolved := func(node ast.Node, query ast.Expr, reason string) error {
		// For a bad receiver or an escape there is no verified SQL argument.
		// Point to the worker's candidate definition as well as the bad use.
		var pos token.Pos
		if id, ok := ast.Unparen(query).(*ast.Ident); ok {
			pos = info.Uses[id].Pos()
		} else if query != nil {
			pos = query.Pos()
		} else if origin := pkg.Types.Scope().Lookup("candidateSQL"); origin != nil {
			pos = origin.Pos()
		}
		var candidate string
		if pos.IsValid() {
			candidate = fmt.Sprintf(" (candidate query at %s)", pkg.Fset.Position(pos))
		}
		return fmt.Errorf("%s: unresolved files.task.queue source%s: %s", pkg.Fset.Position(node.Pos()), candidate, reason)
	}
	var scanned bool
	for _, file := range pkg.Syntax {
		scans := make(map[ast.Expr]*ast.SelectorExpr)
		for node := range ast.Preorder(file) {
			switch n := node.(type) {
			case *ast.CallExpr:
				if method, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok && method.Sel.Name == "Scan" && len(n.Args) >= 5 {
					scans[ast.Unparen(n.Args[4])] = method
				}
				continue
			case *ast.AssignStmt:
				if !slices.ContainsFunc(n.Lhs, isQueue) {
					continue
				}
			case *ast.RangeStmt:
				if !isQueue(n.Key) && !isQueue(n.Value) {
					continue
				}
			case *ast.CompositeLit:
				if !sameJobLayout(info.TypeOf(n), task) || zeroJobValue(info, n) {
					continue
				}
			case *ast.UnaryExpr:
				if n.Op != token.AND || !isQueue(n.X) {
					continue
				}
				scan := scans[n]
				if scan == nil {
					return unresolved(n, nil, "address escapes; use &task.queue only as the fifth Scan argument")
				}
				query := fileCandidateSQL(info, scan)
				if query == nil {
					return unresolved(scan, nil, "unsupported receiver; use database/sql QueryRowContext(...).Scan(...) directly")
				}
				sql, ok := constantSQLString(info, query)
				if !ok {
					return unresolved(scan, query, "dynamic candidate SQL; use a constant query")
				}
				names := archmap.FileCandidateQueues(sql)
				if len(names) == 0 {
					return unresolved(scan, query, "unsupported candidate SQL shape; restore the fifth q.queue projection and literal CASE or update FileCandidateQueues and its tests")
				}
				for _, name := range names {
					if found[name] == "" {
						found[name] = "lease queue"
					}
				}
				scanned = true
				continue
			default:
				continue
			}
			return unresolved(node, nil, "unexpected assignment; populate task.queue only through the candidate Scan")
		}
	}
	if !scanned {
		return fmt.Errorf("missing files.task.queue candidate scan")
	}
	return nil
}

func fileCandidateSQL(info *types.Info, method *ast.SelectorExpr) ast.Expr {
	if qualifiedType(info.TypeOf(method.X)) != "database/sql.Row" {
		return nil
	}
	query, ok := ast.Unparen(method.X).(*ast.CallExpr)
	if !ok {
		return nil
	}
	row, ok := ast.Unparen(query.Fun).(*ast.SelectorExpr)
	if !ok || row.Sel.Name != "QueryRowContext" {
		return nil
	}
	selection := info.Selections[row]
	sink := resolveSQLSink(selection)
	if sink.kind != sqlTextSink || selection.Kind() != types.MethodVal || sink.argument >= len(query.Args) {
		return nil
	}
	return query.Args[sink.argument]
}
