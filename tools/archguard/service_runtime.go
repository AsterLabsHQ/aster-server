package archguard

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// Keep execution sites until the entry point is known. A package in the
// import graph can also implement CLI jobs and ports omitted by Wire.
type sqlSites map[token.Pos]archmap.RuntimeSQL

func (s sqlSites) record(node ast.Node, effects archmap.RuntimeSQL) {
	dst := s[node.Pos()]
	mergeSQL(&dst, effects)
	s[node.Pos()] = dst
}

func mergeSQL(dst *archmap.RuntimeSQL, src archmap.RuntimeSQL) {
	dst.Reads = append(dst.Reads, src.Reads...)
	dst.Writes = append(dst.Writes, src.Writes...)
	dst.Routines = append(dst.Routines, src.Routines...)
	dst.Locks = append(dst.Locks, src.Locks...)
	dst.Upserts = append(dst.Upserts, src.Upserts...)
	dst.InsertReads = append(dst.InsertReads, src.InsertReads...)
}

func (b serviceBoundaries) writeGrants(module string, loaded []*packages.Package, inventory archmap.SQLInventory, owners map[string]string, sites sqlSites, output *archmap.GrantReports) error {
	// Use exactly the Linux production imports loaded for binary_dependencies.
	// Only build bodies for the union of the deployed binaries' local packages.
	entries := make(map[string]string)
	for name, service := range b.Services {
		if service.Status == "deployed" {
			entries[module+"/"+service.Entry] = name
		}
	}
	var roots []*packages.Package
	for _, pkg := range loaded {
		if entries[pkg.PkgPath] != "" {
			roots = append(roots, pkg)
		}
	}
	if len(roots) != len(entries) {
		return fmt.Errorf("missing deployed service entry")
	}
	var local []*packages.Package
	packages.Visit(roots, func(p *packages.Package) bool {
		if len(p.Syntax) == 0 {
			return false
		}
		local = append(local, p)
		return true
	}, nil)
	prog, built := ssautil.Packages(local, ssa.BuildSerially|ssa.InstantiateGenerics)
	prog.Build()
	positions := make([]token.Pos, 0, len(sites))
	for pos := range sites {
		positions = append(positions, pos)
	}
	slices.Sort(positions)
	direct := make(map[string]archmap.RuntimeSQL)
	for _, pkg := range built {
		name := entries[pkg.Pkg.Path()]
		if name == "" {
			continue
		}
		direct[name] = sites.reachable(pkg, positions, pkg.Func("main"))
	}
	if roots := relayRoots(prog, module); len(roots) != 0 {
		direct["relay"] = sites.follow(prog, positions, roots)
	}
	inventory.LockColumns = b.DBLockColumns
	return archmap.WriteServiceGrants(output, inventory, owners, direct, b.DBExceptionTasks)
}

// The message relay runs from the shared binary under an account of its own.
// Only its queue operations and backlog reader need grants.
func relayRoots(prog *ssa.Program, module string) []*ssa.Function {
	port := prog.ImportedPackage(module + "/internal/biz/eventbus")
	store := prog.ImportedPackage(module + "/internal/data/outbox")
	if port == nil || store == nil || port.Type("MessageRelayQueue") == nil || store.Type("Service") == nil {
		return nil
	}
	service := types.NewPointer(store.Type("Service").Type())
	roots := []*ssa.Function{prog.LookupMethod(service, store.Pkg, "EventBacklogSnapshot")}
	queue := port.Type("MessageRelayQueue").Type().Underlying().(*types.Interface)
	for method := range queue.Methods() {
		roots = append(roots, prog.LookupMethod(service, store.Pkg, method.Name()))
	}
	return roots
}

// Include function values (callbacks, bound methods and transaction closures)
// and the methods of each interface actually supplied by the binary. Following
// every method of the concrete receiver would e.g. turn TenantLookup into the
// entire identity repository. No external dependency imports the data layer.
func (s sqlSites) reachable(pkg *ssa.Package, positions []token.Pos, roots ...*ssa.Function) archmap.RuntimeSQL {
	return s.follow(pkg.Prog, positions, append(roots, pkg.Func("init")))
}

func (s sqlSites) follow(prog *ssa.Program, positions []token.Pos, queue []*ssa.Function) archmap.RuntimeSQL {
	var result archmap.RuntimeSQL
	seen := make(map[*ssa.Function]bool)
	// An assembled writer can satisfy many transaction ports. A method
	// needs both a binding and an invocation, in either discovery order.
	type dispatch struct {
		invoked bool
		targets []*ssa.Function
	}
	// typeutil.Map compares signatures with types.Identical, ignoring
	// receiver and parameter names but retaining the parameter types.
	methods := make(map[string]*typeutil.Map)
	lookup := func(method *types.Func) *dispatch {
		set := methods[method.Id()]
		if set == nil {
			set = new(typeutil.Map)
			methods[method.Id()] = set
		}
		if found := set.At(method.Type()); found != nil {
			return found.(*dispatch)
		}
		entry := new(dispatch)
		set.Set(method.Type(), entry)
		return entry
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		if fn == nil || seen[fn] {
			continue
		}
		seen[fn] = true
		if node := fn.Syntax(); node != nil {
			index, _ := slices.BinarySearch(positions, node.Pos())
			for _, pos := range positions[index:] {
				if pos >= node.End() {
					break
				}
				mergeSQL(&result, s[pos])
				result.RecordSources(s[pos], sqlOrigin(fn))
			}
		}
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				if call, ok := instr.(ssa.CallInstruction); ok && call.Common().IsInvoke() {
					entry := lookup(call.Common().Method)
					if !entry.invoked {
						entry.invoked = true
						queue = append(queue, entry.targets...)
					}
				}
				// Wire's package-level ProviderSets box constructors in any.
				// They are inputs to generation, not runtime callbacks.
				if box, ok := instr.(*ssa.MakeInterface); ok && fn.Name() == "init" && box.Type().Underlying().(*types.Interface).Empty() {
					if _, provider := box.X.(*ssa.Function); provider {
						continue
					}
				}
				var operands [8]*ssa.Value
				for _, op := range instr.Operands(operands[:0]) {
					if ref, ok := (*op).(*ssa.Function); ok {
						queue = append(queue, ref)
					}
				}
				conversion, ok := instr.(*ssa.MakeInterface)
				if !ok {
					continue
				}
				iface := conversion.Type().Underlying().(*types.Interface)
				for method := range iface.Methods() {
					impl := prog.LookupMethod(conversion.X.Type(), method.Pkg(), method.Name())
					entry := lookup(method)
					if entry.invoked {
						queue = append(queue, impl)
					} else {
						entry.targets = append(entry.targets, impl)
					}
				}
			}
		}
	}
	return result
}

// Use the enclosing declared function for nested anonymous functions.
func sqlOrigin(fn *ssa.Function) string {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	if fn.Pkg == nil {
		return fn.String()
	}
	path := fn.Pkg.Pkg.Path()
	if _, local, ok := strings.Cut(path, "/internal/"); ok {
		path = local
	}
	name := fn.Name()
	if recv := fn.Signature.Recv(); recv != nil {
		name = strings.TrimPrefix(types.TypeString(recv.Type(), func(*types.Package) string { return "" }), "*") + "." + name
	}
	return path + "." + name
}
