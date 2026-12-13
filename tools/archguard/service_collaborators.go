package archguard

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"os"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func (b serviceBoundaries) transactionCollaborators(ctx context.Context, root, module string, listed []listedPackage) (archmap.TransactionCollaborators, error) {
	var result archmap.TransactionCollaborators
	loaded, err := packages.Load(&packages.Config{
		Context: ctx, Dir: root, Mode: packages.LoadSyntax, BuildFlags: []string{"-mod=readonly"},
		Env: append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPACKAGESDRIVER=off"),
	}, module+"/internal/data")
	if err != nil {
		return result, fmt.Errorf("load data composition root: %w", err)
	}
	if len(loaded) != 1 {
		return result, fmt.Errorf("expected one data composition root, got %d", len(loaded))
	}
	if len(loaded[0].Errors) != 0 {
		return result, loaded[0].Errors[0]
	}
	b.collectAssemblies(module, loaded[0], &result)
	b.collectDataImports(module, listed, &result)
	slices.SortFunc(result.Composition, func(a, b archmap.ServiceComposition) int {
		return cmp.Or(strings.Compare(a.Package, b.Package), strings.Compare(a.Function, b.Function))
	})
	return result, nil
}

// A tx contract belongs to its domain for wiring purposes. Shared infrastructure
// and authorization packages do not represent a service on either end.
func (b serviceBoundaries) collaboratorService(path string) string {
	path = strings.Replace(path, "internal/data/tx/", "internal/data/", 1)
	service := b.dataService(path)
	if _, ok := b.Services[service]; ok {
		return service
	}
	return ""
}

func (b serviceBoundaries) collectDataImports(module string, listed []listedPackage, result *archmap.TransactionCollaborators) {
	implementation := func(path string) bool {
		return strings.HasPrefix(path, "internal/data/") && !strings.HasPrefix(path, "internal/data/query/") && !strings.HasPrefix(path, "internal/data/tx/")
	}
	for _, pkg := range listed {
		from := strings.TrimPrefix(pkg.ImportPath, module+"/")
		if !implementation(from) {
			continue
		}
		owner := b.collaboratorService(from)
		services := make(map[string]bool)
		for _, dep := range pkg.Imports {
			to := strings.TrimPrefix(dep, module+"/")
			target := b.collaboratorService(to)
			if target == "" || target == owner {
				continue
			}
			if owner == "" {
				// Shared coordinators such as projectevents also use tx contracts.
				services[target] = true
			} else if implementation(to) {
				result.DirectImports = append(result.DirectImports, archmap.ServiceImport{
					FromPackage: from, FromService: owner, ToPackage: to, ToService: target,
				})
			}
		}
		if len(services) > 1 {
			result.Composition = append(result.Composition, archmap.ServiceComposition{Package: from, Services: slices.Sorted(maps.Keys(services))})
		}
	}
	slices.SortFunc(result.DirectImports, func(a, b archmap.ServiceImport) int {
		return cmp.Or(strings.Compare(a.FromPackage, b.FromPackage), strings.Compare(a.ToPackage, b.ToPackage))
	})
}

func (b serviceBoundaries) collectAssemblies(module string, pkg *packages.Package, result *archmap.TransactionCollaborators) {
	typeService := func(t types.Type) string {
		if named := unwrapNamedType(t); named != nil && named.Obj().Pkg() != nil {
			return b.collaboratorService(strings.TrimPrefix(named.Obj().Pkg().Path(), module+"/"))
		}
		return ""
	}
	info := pkg.TypesInfo
	bodies := make(map[*types.Func]*ast.BlockStmt)
	owners := make(map[*types.Func]string)
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			if f, ok := decl.(*ast.FuncDecl); ok && f.Body != nil {
				fn := info.Defs[f.Name].(*types.Func)
				bodies[fn] = f.Body
				owners[fn] = assemblyOwner(fn, f.Body, info, typeService)
			}
		}
	}
	for fn := range bodies {
		name := fn.Name()
		if recv := fn.Signature().Recv(); recv != nil {
			name = namedType(recv.Type()) + "." + name
		}
		owner := owners[fn]
		services := make(map[string]bool)
		seen := make(map[*types.Func]bool)
		var visit func(*types.Func)
		visit = func(current *types.Func) {
			if seen[current] {
				return
			}
			seen[current] = true
			for node := range ast.Preorder(bodies[current]) {
				id, ok := node.(*ast.Ident)
				if !ok {
					continue
				}
				obj := info.Uses[id]
				if obj == nil || obj.Pkg() == nil {
					continue
				}
				services[b.collaboratorService(strings.TrimPrefix(obj.Pkg().Path(), module+"/"))] = true
				services[typeService(obj.Type())] = true
				// Expand local helpers such as workItemRecordWrites, stopping at
				// another service's constructor instead of taking its own closure.
				if helper, ok := obj.(*types.Func); ok && bodies[helper] != nil {
					services[owners[helper]] = true
					if owner != "" && owners[helper] == owner {
						visit(helper)
					}
				}
			}
		}
		visit(fn)
		delete(services, "")
		delete(services, owner)
		targets := slices.Sorted(maps.Keys(services))
		if owner != "" && len(targets) > 0 {
			result.Assemblies = append(result.Assemblies, archmap.ServiceAssembly{Function: name, Owner: owner, Collaborators: targets})
		} else if owner == "" && len(targets) > 1 {
			result.Composition = append(result.Composition, archmap.ServiceComposition{Function: name, Services: targets})
		}
	}
	slices.SortFunc(result.Assemblies, func(a, b archmap.ServiceAssembly) int {
		return cmp.Or(strings.Compare(a.Owner, b.Owner), strings.Compare(a.Function, b.Function))
	})
}

// Prefer declared results. A provider returning a business interface can still
// reveal its concrete implementation in a return expression, outside closures.
func assemblyOwner(fn *types.Func, body *ast.BlockStmt, info *types.Info, service func(types.Type) string) string {
	found := make(map[string]bool)
	add := func(t types.Type) {
		if owner := service(t); owner != "" {
			found[owner] = true
		}
	}
	addTuple := func(tuple *types.Tuple) {
		for result := range tuple.Variables() {
			add(result.Type())
		}
	}
	addTuple(fn.Signature().Results())
	if len(found) == 0 {
		ast.Inspect(body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				for _, expr := range n.Results {
					if tuple, ok := info.TypeOf(expr).(*types.Tuple); ok {
						addTuple(tuple)
					} else {
						add(info.TypeOf(expr))
					}
				}
			}
			return true
		})
	}
	if len(found) == 1 {
		for owner := range found {
			return owner
		}
	}
	return ""
}
