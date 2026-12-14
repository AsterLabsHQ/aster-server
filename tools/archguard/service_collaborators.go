package archguard

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func (b serviceBoundaries) transactionCollaborators(module string, listed []listedPackage, loaded []*packages.Package) (archmap.TransactionCollaborators, error) {
	var result archmap.TransactionCollaborators
	if !slices.ContainsFunc(loaded, func(pkg *packages.Package) bool {
		return pkg.PkgPath == module+"/internal/data"
	}) {
		return result, fmt.Errorf("missing data composition root %s/internal/data", module)
	}
	if err := b.collectWireDeclarations(module, loaded, &result); err != nil {
		return result, err
	}
	if err := b.collectAssemblies(module, loaded, &result); err != nil {
		return result, err
	}
	b.collectDataImports(module, listed, &result)
	slices.SortFunc(result.Assemblies, func(a, b archmap.ServiceAssembly) int {
		return cmp.Or(strings.Compare(a.Owner, b.Owner), strings.Compare(a.Function, b.Function), slices.Compare(a.Collaborators, b.Collaborators))
	})
	sortComposition(result.Composition)
	return result, nil
}

func sortComposition(items []archmap.ServiceComposition) {
	slices.SortFunc(items, func(a, b archmap.ServiceComposition) int {
		return cmp.Or(strings.Compare(a.Package, b.Package), strings.Compare(a.Function, b.Function), slices.Compare(a.Services, b.Services))
	})
}

// A tx contract belongs to its domain for wiring purposes. Shared infrastructure
// and authorization packages do not represent a service on either end.
func (b serviceBoundaries) collaboratorService(path string) string {
	// The assembly's hosting process does not own its constructors' results.
	if _, ok := b.Assemblies[path]; ok {
		return ""
	}
	// All production data packages have already passed registry validation.
	service, _ := b.dataService(path)
	if _, ok := b.Services[service]; ok {
		return service
	}
	return ""
}

func (b serviceBoundaries) collectDataImports(module string, listed []listedPackage, result *archmap.TransactionCollaborators) {
	implementation := func(path string) bool {
		return strings.HasPrefix(path, "internal/data/") && !strings.HasPrefix(path, assemblyPrefix) &&
			!strings.HasPrefix(path, "internal/data/query/") && !strings.HasPrefix(path, "internal/data/tx/")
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

func (b serviceBoundaries) collectAssemblies(module string, loaded []*packages.Package, result *archmap.TransactionCollaborators) error {
	typeService := func(t types.Type) string {
		if named := unwrapNamedType(t); named != nil && named.Obj().Pkg() != nil {
			return b.collaboratorService(strings.TrimPrefix(named.Obj().Pkg().Path(), module+"/"))
		}
		return ""
	}
	// Index all composition roots together so calls between them retain the
	// same collaborator closure as calls within a single package.
	type constructor struct {
		body  *ast.BlockStmt
		info  *types.Info
		owner string
		name  string // Empty for helpers expanded only through their callers.
	}
	constructors := make(map[*types.Func]constructor)
	// The inventory omits package paths, so names must be unique across roots.
	names := make(map[string]string)
	for _, pkg := range loaded {
		path := strings.TrimPrefix(pkg.PkgPath, module+"/")
		_, assembly := b.Assemblies[path]
		projectEvents := path == "internal/data/projectevents"
		if path != "internal/data" && !assembly && !projectEvents {
			continue
		}
		info := pkg.TypesInfo
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				f, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				fn := info.Defs[f.Name].(*types.Func)
				name := fn.Name()
				if recv := fn.Signature().Recv(); recv != nil {
					name = namedType(recv.Type()) + "." + name
				}
				// Only the Writer wrapper moved out of the data root. Expand
				// NewWriter through its callers (including newProjectEvents)
				// without counting the split constructor a second time.
				if projectEvents && !strings.HasPrefix(name, "Writer.") {
					if name == "NewWriter" && f.Body != nil {
						constructors[fn] = constructor{body: f.Body, info: info, owner: assemblyOwner(fn, f.Body, info, typeService)}
					}
					continue
				}
				if prev, ok := names[name]; ok && prev != pkg.PkgPath && name != "init" {
					return fmt.Errorf("duplicate assembly function %s in %s and %s: rename one of them", name, prev, pkg.PkgPath)
				}
				names[name] = pkg.PkgPath
				if f.Body != nil {
					constructors[fn] = constructor{f.Body, info, assemblyOwner(fn, f.Body, info, typeService), name}
				}
			}
		}
	}
	for fn, root := range constructors {
		if root.name == "" {
			continue
		}
		name := root.name
		owner := root.owner
		services := make(map[string]bool)
		seen := make(map[*types.Func]bool)
		var visit func(*types.Func)
		visit = func(current *types.Func) {
			if seen[current] {
				return
			}
			seen[current] = true
			currentFn := constructors[current]
			for node := range ast.Preorder(currentFn.body) {
				id, ok := node.(*ast.Ident)
				if !ok {
					continue
				}
				obj := currentFn.info.Uses[id]
				if obj == nil || obj.Pkg() == nil {
					continue
				}
				services[b.collaboratorService(strings.TrimPrefix(obj.Pkg().Path(), module+"/"))] = true
				services[typeService(obj.Type())] = true
				// Expand local helpers such as workItemRecordWrites, stopping at
				// another service's constructor instead of taking its own closure.
				if helper, ok := obj.(*types.Func); ok && constructors[helper].body != nil {
					target := constructors[helper].owner
					services[target] = true
					if target == "" || target == owner {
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
	return nil
}

type wireBinding struct {
	owner, target, expression string
}

// Provider sets can live alongside implementations outside the composition roots.
func (b serviceBoundaries) collectWireDeclarations(module string, loaded []*packages.Package, result *archmap.TransactionCollaborators) error {
	data := module + "/internal/data"
	providers := make(map[*types.Func]map[string]bool)
	bindings := make(map[wireBinding]bool)
	for _, pkg := range loaded {
		if pkg.PkgPath != data && !strings.HasPrefix(pkg.PkgPath, data+"/") {
			continue
		}
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				d, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				if err := b.collectWireBindings(module, pkg, d, providers, bindings); err != nil {
					return err
				}
			}
		}
	}
	for binding := range bindings {
		result.Assemblies = append(result.Assemblies, archmap.ServiceAssembly{
			Function: binding.expression, Owner: binding.owner, Collaborators: []string{binding.target},
		})
	}
	for fn, targets := range providers {
		path := strings.TrimPrefix(fn.Pkg().Path(), module+"/")
		result.Assemblies = append(result.Assemblies, archmap.ServiceAssembly{
			Function: path + "." + fn.Name(), Owner: b.collaboratorService(path), Collaborators: slices.Sorted(maps.Keys(targets)),
		})
	}
	return nil
}

// Inspect package initializers, including provider sets composed into other sets.
// Wire takes pointers to the interface and implementation types. A binding from
// a business port is owned by its domain even though ordinary assembly ownership
// is inferred only from data types.
func (b serviceBoundaries) collectWireBindings(module string, pkg *packages.Package, decl *ast.GenDecl, providers map[*types.Func]map[string]bool, bindings map[wireBinding]bool) error {
	info := pkg.TypesInfo
	relative := func(pkg *types.Package) string { return strings.TrimPrefix(pkg.Path(), module+"/") }
	bindingType := func(arg ast.Expr) (string, string, error) {
		ptr, ok := types.Unalias(info.TypeOf(arg)).(*types.Pointer)
		if !ok {
			return "", "", fmt.Errorf("wire.Bind expects a pointer, got %s", info.TypeOf(arg))
		}
		t := types.Unalias(ptr.Elem())
		named := unwrapNamedType(t)
		if named == nil || named.Obj().Pkg() == nil {
			return "", "", fmt.Errorf("wire.Bind cannot classify %s", t)
		}
		path := relative(named.Obj().Pkg())
		if domain, ok := strings.CutPrefix(path, "internal/biz/"); ok {
			// Worker and broker ports are shared by multiple services.
			if domain == "workflow" || domain == "eventbus" {
				return "", "", nil
			}
			if !strings.HasPrefix(domain, "query/") {
				domain, _, _ = strings.Cut(domain, "/")
			}
			service := b.collaboratorService("internal/data/" + domain)
			if service == "" {
				return "", "", fmt.Errorf("wire.Bind has unclassified business type %s", types.TypeString(t, relative))
			}
			return service, types.TypeString(t, relative), nil
		}
		service, err := b.dataService(path)
		if service == archmap.PerServiceInfra {
			return "", "", nil
		}
		if _, ok := b.Services[service]; err != nil || !ok || strings.HasPrefix(path, assemblyPrefix) {
			return "", "", fmt.Errorf("wire.Bind has unclassified type %s", types.TypeString(t, relative))
		}
		return service, types.TypeString(t, relative), nil
	}
	for node := range ast.Preorder(decl) {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		fn := typeutil.StaticCallee(info, call)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/google/wire" {
			continue
		}
		if fn.Name() == "NewSet" {
			b.collectProviderContracts(module, info, call.Args, providers)
			continue
		}
		if fn.Name() != "Bind" || len(call.Args) != 2 {
			continue
		}
		owner, iface, err := bindingType(call.Args[0])
		if err != nil {
			return fmt.Errorf("%s: %w", pkg.Fset.Position(call.Pos()), err)
		}
		target, impl, err := bindingType(call.Args[1])
		if err != nil {
			return fmt.Errorf("%s: %w", pkg.Fset.Position(call.Pos()), err)
		}
		if owner != "" && target != "" && owner != target {
			expression := fmt.Sprintf("wire.Bind(new(%s), new(%s))", iface, impl)
			bindings[wireBinding{owner, target, expression}] = true
		}
	}
	return nil
}

// A subpackage provider may consume a tx contract without the root naming
// that contract anywhere. Merge registrations shared by several Wire sets.
func (b serviceBoundaries) collectProviderContracts(module string, info *types.Info, args []ast.Expr, providers map[*types.Func]map[string]bool) {
	for _, arg := range args {
		fn := typeutil.StaticCallee(info, &ast.CallExpr{Fun: arg})
		if fn == nil || fn.Pkg() == nil {
			continue
		}
		owner := b.collaboratorService(strings.TrimPrefix(fn.Pkg().Path(), module+"/"))
		if owner == "" {
			continue
		}
		sig := info.TypeOf(arg).(*types.Signature)
		for param := range sig.Params().Variables() {
			named := unwrapNamedType(param.Type())
			if named == nil || named.Obj().Pkg() == nil {
				continue
			}
			path := strings.TrimPrefix(named.Obj().Pkg().Path(), module+"/")
			if !strings.HasPrefix(path, "internal/data/tx/") {
				continue
			}
			if target := b.collaboratorService(path); target != "" && target != owner {
				if providers[fn] == nil {
					providers[fn] = make(map[string]bool)
				}
				providers[fn][target] = true
			}
		}
	}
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
