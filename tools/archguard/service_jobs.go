package archguard

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

func checkServiceJobs(root, module string, loaded []*packages.Package, jobs map[string]string) error {
	runner := module + "/pkg/jobrunner"
	leases := module + "/internal/data/jobs"
	found := make(map[string]string)
	for _, pkg := range loaded {
		if packageBelow(pkg.PkgPath, module+"/test") {
			continue
		}
		for _, file := range pkg.Syntax {
			if err := collectServiceJobs(root, pkg, file, runner, leases, found); err != nil {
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

// A promoted field is the same object as the field on its declaring type.
func selectsJobField(sel *types.Selection, path, typ, name string) bool {
	if sel == nil || sel.Kind() != types.FieldVal || sel.Obj().Name() != name {
		return false
	}
	pkg := sel.Obj().Pkg()
	if pkg == nil || pkg.Path() != path || pkg.Scope().Lookup(typ) == nil {
		return false
	}
	field, _, _ := types.LookupFieldOrMethod(pkg.Scope().Lookup(typ).Type(), false, pkg, name)
	return field == sel.Obj()
}

// File workers construct one Queue per element of a literal string slice.
// Track the range variable by identity and reject reassignment or escape.
func serviceJobRanges(pkg *packages.Package, file *ast.File, runner, leases string) (map[types.Object][]ast.Expr, error) {
	info := pkg.TypesInfo
	ranges := make(map[types.Object][]ast.Expr)
	for node := range ast.Preorder(file) {
		var targets []ast.Expr
		switch stmt := node.(type) {
		case *ast.FuncDecl:
			fn := info.Defs[stmt.Name].(*types.Func)
			if i := jobArgument(fn, runner, leases); i >= 0 && i < fn.Signature().Params().Len() {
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
				if selectsJobField(info.Selections[expr], runner, "Queue", "Name") {
					return nil, fmt.Errorf("%s: jobrunner.Queue.Name must be set at construction", pkg.Fset.Position(expr.Pos()))
				}
				if selectsJobField(info.Selections[expr], leases, "Key", "Queue") {
					return nil, fmt.Errorf("%s: jobs.Key.Queue must be set at construction", pkg.Fset.Position(expr.Pos()))
				}
			}
		}
	}
	return ranges, nil
}

func collectServiceJobs(root string, pkg *packages.Package, file *ast.File, runner, leases string, found map[string]string) error {
	ranges, err := serviceJobRanges(pkg, file, runner, leases)
	if err != nil {
		return err
	}
	info := pkg.TypesInfo
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		if err != nil {
			return false
		}
		var name ast.Expr
		lease := false
		switch node := node.(type) {
		case *ast.CompositeLit:
			// Both structs put the queue name first in unkeyed literals.
			var fieldName string
			switch qualifiedType(info.TypeOf(node)) {
			case runner + ".Queue":
				fieldName = "Name"
			case leases + ".Key":
				fieldName, lease = "Queue", true
			default:
				return true
			}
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
			index := jobArgument(fn, runner, leases)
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
		if lease && pkg.PkgPath == strings.TrimSuffix(leases, "/jobs")+"/files" && fileJobKey(info, stack, name) {
			err = collectFileQueues(pkg, found)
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

func fileJobKey(info *types.Info, stack []ast.Node, expr ast.Expr) bool {
	name, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || name.Sel.Name != "queue" || namedType(info.TypeOf(name.X)) != "task" {
		return false
	}
	for _, parent := range slices.Backward(stack) {
		fn, ok := parent.(*ast.FuncDecl)
		if !ok {
			continue
		}
		id, ok := ast.Unparen(name.X).(*ast.Ident)
		return ok && fn.Name.Name == "jobKey" && info.Uses[id] == info.Defs[fn.Name].(*types.Func).Signature().Recv()
	}
	return false
}

// task.queue comes from the fifth column of the worker's candidate query.
// Accept only direct scans and the current literal CASE shape. Reassignments,
// address escapes and a change in projection require explicit review.
func collectFileQueues(pkg *packages.Package, found map[string]string) error {
	info := pkg.TypesInfo
	isQueue := func(expr ast.Expr) bool {
		sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
		return ok && selectsJobField(info.Selections[sel], pkg.PkgPath, "task", "queue")
	}
	var scanned bool
	for _, file := range pkg.Syntax {
		scans := make(map[ast.Expr]*ast.CallExpr)
		for node := range ast.Preorder(file) {
			switch n := node.(type) {
			case *ast.CallExpr:
				if len(n.Args) >= 5 {
					scans[n.Args[4]] = n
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
				if qualifiedType(info.TypeOf(n)) != pkg.PkgPath+".task" || len(n.Elts) == 0 {
					continue
				}
			case *ast.UnaryExpr:
				if n.Op != token.AND || !isQueue(n.X) {
					continue
				}
				if names := fileCandidateQueues(info, scans[n]); len(names) > 0 {
					for _, name := range names {
						if found[name] == "" {
							found[name] = "lease queue"
						}
					}
					scanned = true
					continue
				}
			default:
				continue
			}
			return fmt.Errorf("%s: unresolved files.task.queue source", pkg.Fset.Position(node.Pos()))
		}
	}
	if !scanned {
		return fmt.Errorf("missing files.task.queue candidate scan")
	}
	return nil
}

var (
	fileCandidateArm    = regexp.MustCompile(`^WHEN (?:u\.state='[a-z_]+'|u\.expires_at<=statement_timestamp\(\)) THEN '([a-z0-9_]+)' `)
	fileCandidateSet    = regexp.MustCompile(`(?i)\b(?:UNION|INTERSECT|EXCEPT)\b|;|--|/\*`)
	fileCandidateFilter = regexp.MustCompile(`^END AS queue\) q WHERE (?:u\.state NOT IN \('committed','discarded'\) AND )?q\.queue IS NOT NULL(?: AND |$)`)
)

func fileCandidateQueues(info *types.Info, scan *ast.CallExpr) []string {
	if scan == nil {
		return nil
	}
	method, ok := scan.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Scan" {
		return nil
	}
	query, ok := method.X.(*ast.CallExpr)
	if !ok || len(query.Args) < 2 {
		return nil
	}
	row, ok := query.Fun.(*ast.SelectorExpr)
	if !ok || row.Sel.Name != "QueryRowContext" {
		return nil
	}
	sql, ok := constantSQLString(info, query.Args[1])
	if !ok || fileCandidateSet.MatchString(sql) {
		return nil
	}
	sql = strings.Join(strings.Fields(sql), " ")
	if !strings.HasPrefix(sql, "SELECT u.tenant_id,u.project_id,u.id,u.state,q.queue,") {
		return nil
	}
	projection, rest, ok := strings.Cut(sql, " FROM file_uploads u CROSS JOIN LATERAL (SELECT CASE ")
	if !ok || strings.Contains(strings.ToUpper(projection), "FROM") {
		return nil
	}
	var names []string
	for !fileCandidateFilter.MatchString(rest) {
		match := fileCandidateArm.FindStringSubmatch(rest)
		if match == nil {
			return nil
		}
		names = append(names, match[1])
		rest = rest[len(match[0]):]
	}
	return names
}
