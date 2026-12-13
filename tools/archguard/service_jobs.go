package archguard

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

func checkServiceJobs(ctx context.Context, root, module string, listed []listedPackage, jobs map[string]string) error {
	runner := module + "/pkg/jobrunner"
	leases := module + "/internal/data/jobs"
	var imports []string
	for _, pkg := range listed {
		if packageBelow(pkg.ImportPath, module+"/test") {
			continue
		}
		if slices.Contains(pkg.Imports, runner) || slices.Contains(pkg.Imports, leases) {
			imports = append(imports, pkg.ImportPath)
		}
	}
	found := make(map[string]string)
	if len(imports) > 0 {
		loaded, err := packages.Load(&packages.Config{
			Context: ctx, Dir: root, Mode: packages.LoadSyntax, BuildFlags: []string{"-mod=readonly"},
			Env: append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPACKAGESDRIVER=off"),
		}, imports...)
		if err != nil {
			return fmt.Errorf("load job and lease callers: %w", err)
		}
		for _, pkg := range loaded {
			if len(pkg.Errors) != 0 {
				return pkg.Errors[0]
			}
			for _, file := range pkg.Syntax {
				if err := collectServiceJobs(pkg, file, runner, leases, found); err != nil {
					return err
				}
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

// File workers construct one Queue per element of a literal string slice.
// Track the range variable by identity and reject reassignment or escape.
func serviceJobRanges(pkg *packages.Package, file *ast.File, runner, leases string) (map[types.Object][]ast.Expr, error) {
	info := pkg.TypesInfo
	ranges := make(map[types.Object][]ast.Expr)
	for node := range ast.Preorder(file) {
		var targets []ast.Expr
		switch stmt := node.(type) {
		case *ast.AssignStmt:
			targets = stmt.Lhs
		case *ast.RangeStmt:
			if stmt.Tok == token.ASSIGN {
				targets = []ast.Expr{stmt.Key, stmt.Value}
			} else if id, ok := stmt.Value.(*ast.Ident); ok {
				if list, ok := ast.Unparen(stmt.X).(*ast.CompositeLit); ok {
					ranges[info.Defs[id]] = list.Elts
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
				if expr.Sel.Name == "Name" && qualifiedType(info.TypeOf(expr.X)) == runner+".Queue" {
					return nil, fmt.Errorf("%s: jobrunner.Queue.Name must be set at construction", pkg.Fset.Position(expr.Pos()))
				}
				if expr.Sel.Name == "Queue" && qualifiedType(info.TypeOf(expr.X)) == leases+".Key" {
					return nil, fmt.Errorf("%s: jobs.Key.Queue must be set at construction", pkg.Fset.Position(expr.Pos()))
				}
			}
		}
	}
	return ranges, nil
}

func collectServiceJobs(pkg *packages.Package, file *ast.File, runner, leases string, found map[string]string) error {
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
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != runner || fn.Name() != "Periodic" {
				return true
			}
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
					if ast.Unparen(parent.Fun) == callee && len(parent.Args) != 0 {
						name = parent.Args[0]
					}
				}
				break
			}
		default:
			return true
		}
		values := []ast.Expr{name}
		if id, ok := ast.Unparen(name).(*ast.Ident); ok {
			if names := ranges[info.Uses[id]]; len(names) > 0 {
				values = names
			}
		}
		for _, expr := range values {
			value, ok := constantSQLString(info, expr)
			if lease && !ok && runnerLeaseName(pkg, leases, stack, expr) {
				continue
			}
			if !ok || strings.TrimSpace(value) == "" {
				source := "jobrunner"
				if lease {
					source = "lease queue"
				}
				err = fmt.Errorf("%s: unresolved %s name", pkg.Fset.Position(node.Pos()), source)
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

// Only these two adapters forward a dynamic name already inventoried at
// jobrunner creation. New lease paths must not silently skip registration.
func runnerLeaseName(pkg *packages.Package, leases string, stack []ast.Node, expr ast.Expr) bool {
	data := strings.TrimSuffix(leases, "/jobs")
	for _, parent := range slices.Backward(stack) {
		fn, ok := parent.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch name := ast.Unparen(expr).(type) {
		case *ast.SelectorExpr:
			// files.task.queue is populated by the candidate SQL query.
			return pkg.PkgPath == data+"/files" && fn.Name.Name == "jobKey" &&
				name.Sel.Name == "queue" && namedType(pkg.TypesInfo.TypeOf(name.X)) == "task"
		case *ast.Ident:
			// scanAutomationJob receives the selected queue as its third parameter.
			params := pkg.TypesInfo.Defs[fn.Name].(*types.Func).Signature().Params()
			return pkg.PkgPath == data+"/automation" && fn.Name.Name == "scanAutomationJob" &&
				params.Len() == 3 && pkg.TypesInfo.Uses[name] == params.At(2)
		}
		return false
	}
	return false
}
