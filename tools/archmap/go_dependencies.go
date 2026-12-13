package archmap

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

type goSymbolKey struct {
	packagePath string
	receiver    string
	name        string
}

type goSymbol struct {
	key         goSymbolKey
	source      string
	line        int
	context     string
	declaration ast.Node
	fileSet     *token.FileSet
	info        *types.Info
}

func (s goSymbol) name() string {
	base := path.Base(s.key.packagePath)
	if s.key.receiver != "" {
		return base + ".(" + s.key.receiver + ")." + s.key.name
	}
	return base + "." + s.key.name
}

type goReference struct {
	from, to goSymbolKey
	kind     string
}

type goAnalysis struct {
	symbols    map[goSymbolKey]goSymbol
	files      map[string][]goSymbolKey
	references map[goReference][]int
	calls      map[goSymbolKey]map[goSymbolKey]struct{}
}

// WriteGoDependencyMap resolves calls and named types against the selected
// production build. sourceRoot is the frozen archive, not the generator tree.
func WriteGoDependencyMap(ctx context.Context, sourceRoot, baseline string, output io.Writer) error {
	config := &packages.Config{
		Context: ctx,
		Dir:     sourceRoot,
		Mode:    packages.LoadSyntax,
		Env: append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOWORK=off",
			"GOPACKAGESDRIVER=off", "GOFLAGS="),
		BuildFlags: []string{"-mod=readonly"},
	}
	// The frozen revision can have a different module path from this checkout.
	loaded, err := packages.Load(config, "./internal/store", "./internal/api")
	if err != nil {
		return fmt.Errorf("load frozen Go packages: %w", err)
	}
	if n := packages.PrintErrors(loaded); n != 0 {
		return fmt.Errorf("load frozen Go packages: %d Go errors", n)
	}
	if len(loaded) != 2 {
		return fmt.Errorf("expected both frozen packages, loaded %d", len(loaded))
	}
	analysis := goAnalysis{
		symbols:    make(map[goSymbolKey]goSymbol),
		files:      make(map[string][]goSymbolKey),
		references: make(map[goReference][]int),
		calls:      make(map[goSymbolKey]map[goSymbolKey]struct{}),
	}
	for _, pkg := range loaded {
		if err := analysis.collectPackage(sourceRoot, pkg); err != nil {
			return err
		}
	}
	analysis.collectReferences()
	return analysis.write(output, baseline)
}

func (a *goAnalysis) collectPackage(sourceRoot string, pkg *packages.Package) error {
	for _, file := range pkg.Syntax {
		filename, err := filepath.Rel(sourceRoot, pkg.Fset.PositionFor(file.Pos(), false).Filename)
		if err != nil {
			return err
		}
		filename = filepath.ToSlash(filename)
		a.files[filename] = nil
		for _, declaration := range file.Decls {
			switch decl := declaration.(type) {
			case *ast.FuncDecl:
				a.addSymbol(pkg, filename, decl.Name, decl)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						a.addSymbol(pkg, filename, spec.Name, spec)
					case *ast.ValueSpec:
						for index, name := range spec.Names {
							var node ast.Node
							if index == 0 {
								node = spec
							}
							a.addSymbol(pkg, filename, name, node)
						}
					}
				}
			}
		}
	}
	return nil
}

func (a *goAnalysis) addSymbol(pkg *packages.Package, source string, name *ast.Ident, declaration ast.Node) {
	if name.Name == "_" {
		return
	}
	object := pkg.TypesInfo.Defs[name]
	if object == nil {
		return
	}
	key := goKey(object)
	line := pkg.Fset.PositionFor(name.Pos(), false).Line
	if name.Name == "init" {
		// Go permits multiple package initializers with the name init.
		key.name = fmt.Sprintf("init@%s:%d", source, line)
	}
	a.symbols[key] = goSymbol{
		key: key, source: source, line: line, context: goDeclarationContext(source, name.Name),
		declaration: declaration, fileSet: pkg.Fset, info: pkg.TypesInfo,
	}
	a.files[source] = append(a.files[source], key)
}

func goKey(object types.Object) goSymbolKey {
	key := goSymbolKey{name: object.Name()}
	if pkg := object.Pkg(); pkg != nil {
		key.packagePath = pkg.Path()
	}
	if function, ok := object.(*types.Func); ok {
		signature := function.Origin().Signature()
		if receiver := signature.Recv(); receiver != nil {
			_, key.receiver = goNamedType(receiver.Type())
		}
	}
	return key
}

func goNamedType(typ types.Type) (string, string) {
	typ = types.Unalias(typ)
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(pointer.Elem())
	}
	if named, ok := typ.(*types.Named); ok && named.Obj().Pkg() != nil {
		return named.Obj().Pkg().Path(), named.Obj().Name()
	}
	return "", ""
}

func (a *goAnalysis) collectReferences() {
	for _, source := range a.symbols {
		if source.declaration == nil {
			continue
		}
		ast.Inspect(source.declaration, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				if target, kind, ok := goCallTarget(source.info, node.Fun); ok {
					a.addReference(source, target, kind, node.Pos())
				}
			case *ast.Ident:
				if target, ok := source.info.Uses[node].(*types.TypeName); ok {
					a.addReference(source, goKey(target), "类型", node.Pos())
				}
			}
			return true
		})
	}
	for ref, lines := range a.references {
		slices.Sort(lines)
		a.references[ref] = lines
	}
}

func (a *goAnalysis) addReference(source goSymbol, target goSymbolKey, kind string, position token.Pos) {
	callee, found := a.symbols[target]
	if !found {
		return
	}
	if kind != "类型" {
		if a.calls[source.key] == nil {
			a.calls[source.key] = make(map[goSymbolKey]struct{})
		}
		a.calls[source.key][target] = struct{}{}
	}
	if source.key == target || source.context == callee.context && source.key.packagePath == target.packagePath {
		return
	}
	ref := goReference{from: source.key, to: target, kind: kind}
	a.references[ref] = append(a.references[ref], source.fileSet.PositionFor(position, false).Line)
}

func goCallTarget(info *types.Info, fun ast.Expr) (goSymbolKey, string, bool) {
	fun = ast.Unparen(fun)
	if indexed, ok := fun.(*ast.IndexExpr); ok {
		fun = ast.Unparen(indexed.X)
	}
	if indexed, ok := fun.(*ast.IndexListExpr); ok {
		fun = ast.Unparen(indexed.X)
	}
	var object types.Object
	switch fun := fun.(type) {
	case *ast.Ident:
		object = info.Uses[fun]
	case *ast.SelectorExpr:
		object = info.Uses[fun.Sel]
		if selection := info.Selections[fun]; selection != nil {
			packagePath, receiver := goNamedType(selection.Recv())
			if module, ok := strings.CutSuffix(packagePath, "/internal/api"); ok && receiver == "Store" {
				return goSymbolKey{module + "/internal/store", "Store", fun.Sel.Name}, "Store 接口", true
			}
			// Interfaces other than the API composition contract do not
			// provide a statically known implementation.
			if _, dynamic := selection.Recv().Underlying().(*types.Interface); dynamic {
				return goSymbolKey{}, "", false
			}
		}
	}
	if target, ok := object.(*types.Func); ok {
		return goKey(target), "调用", true
	}
	return goSymbolKey{}, "", false
}
