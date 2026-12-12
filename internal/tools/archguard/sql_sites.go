package archguard

import (
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"ones.local/backend/internal/tools/archmap"
)

type sqlScan struct {
	sites               []string
	entry               map[string]bool
	functions           map[ast.Node]string
	collectTransactions bool
}

// entrySQL returns a fresh, single-use set for one production package. Remove
// these four exact exceptions in V2. Inventory generation cannot authorize SQL.
func entrySQL(path string) map[string]bool {
	switch path {
	case "ones.local/backend/cmd/ones":
		return map[string]bool{
			"cmd/ones/worker_metrics.go observeWorkerBacklog - QueryContext 3a812992134d2db6154f51ee5f1fb9c5edf0630fbb446bbcec48e027e7def872":    true,
			"cmd/ones/worker_metrics.go observeWorkerBacklog - QueryContext 916f5c88679e018244dad13f31838c0423d8c2ed6ce04d978c50342bb6b10810":    true,
			"cmd/ones/worker_metrics.go observeWorkerBacklog - QueryRowContext 8a2f6f270ff3752098de52fd992f0e635f4aaa044ae62ad548ed1add503a880d": true,
		}
	case "ones.local/backend/internal/api":
		return map[string]bool{
			"internal/api/crossspace_composition.go NewCrossSpaceService.CaptureEventAuthorizations - ExecContext df77e21bff1e9e87f4bbe85c16088ee6f4c8ccddd67ba538bfd75df248e969a0": true,
		}
	}
	return nil
}

func sqlDebtKey(file, function, owner, method string) string {
	if owner == "" {
		owner = "-"
	}
	return strings.Join([]string{file, function, owner, method}, " ")
}

// An empty key means the call consumes no migration budget. It does not
// exempt the call from SQL policy. Use physical paths even with //line.
func (scan *sqlScan) sqlSite(root string, pkg *packages.Package, stack []ast.Node, unit ManagedPackage, expressions sqlExpressions,
	call *ast.CallExpr, method string, sink sqlSink,
) (string, error) {
	path, err := filepath.Rel(root, pkg.Fset.PositionFor(call.Pos(), false).Filename)
	if err != nil {
		return "", err
	}
	path = filepath.ToSlash(path)
	function := scan.sqlFunction(pkg.TypesInfo, stack)
	owner := unit.Owner
	switch {
	case strings.HasPrefix(path, "internal/domain/"), strings.HasPrefix(path, "internal/app/command/"):
		// Freeze the number of calls per operation, not the SQL text.
		return sqlDebtKey(path, function, owner, method), nil
	case strings.HasPrefix(path, "internal/app/query/"):
		if sink.kind != sqlTextSink || sink.argument >= len(call.Args) {
			return "", nil // inspectSQLCall rejects opaque execution and writes.
		}
		source, ok := expressions.resolve(call.Args[sink.argument])
		if !ok {
			return "", nil // inspectSQLCall reports the unresolved statement.
		}
		debt, err := archmap.QueryWriteOrLock(source.text)
		if err != nil || !debt {
			return "", err
		}
		// Attribute the debt to the query module, without granting it writes.
		owner, _, _ = strings.Cut(strings.TrimPrefix(path, "internal/app/query/"), "/")
	case entrySQL(pkg.PkgPath) != nil:
		// Only exact calls can consume a composition root exception.
	default:
		return "", nil
	}
	digest := sha256.New()
	// Discard source positions, comments, and import aliases. Print the entire
	// call including the receiver and arguments. Only package identifiers are
	// normalized; a local variable with the same spelling remains significant.
	for node := range ast.Preorder(call) {
		id, ok := node.(*ast.Ident)
		if !ok {
			continue
		}
		if _, ok := pkg.TypesInfo.Uses[id].(*types.PkgName); ok {
			old := id.Name
			defer func() { id.Name = old }()
			id.Name = "_pkg"
		}
	}
	if err := format.Node(digest, token.NewFileSet(), call); err != nil {
		return "", fmt.Errorf("normalize SQL call: %w", err)
	}
	// Bind referenced constants and immutable builders too. Replacing a SQL
	// constant behind an unchanged call must invalidate its permission.
	if sink.argument < len(call.Args) {
		arg := call.Args[sink.argument]
		switch sink.kind {
		case sqlTextSink:
			if source, ok := expressions.resolve(arg); ok {
				fmt.Fprintf(digest, "\x00sql:%q:%v", source.text, source.predicates)
			}
		case sqlCopyTargetSink:
			if target, err := resolveCopyTarget(pkg.TypesInfo, arg); err == nil {
				fmt.Fprintf(digest, "\x00copy:%q", target)
			}
		}
	}
	return fmt.Sprintf("%s %x", sqlDebtKey(path, function, owner, method), digest.Sum(nil)), nil
}

// Index every callback, including those without SQL. Counting only callbacks
// with SQL would let a call move from an occupied sibling into an empty one.
func (scan *sqlScan) sqlFunction(info *types.Info, stack []ast.Node) string {
	file := stack[0]
	if scan.functions[file] == "" {
		scan.functions = map[ast.Node]string{file: "<package>"}
		counts := map[string]int{}
		ast.PreorderStack(file, nil, func(node ast.Node, parents []ast.Node) bool {
			var name string
			switch n := node.(type) {
			case *ast.FuncDecl:
				name = n.Name.Name
				if n.Recv != nil {
					name = namedType(info.TypeOf(n.Recv.List[0].Type)) + "." + name
				}
			case *ast.FuncLit:
				name = scan.enclosingFunction(parents) + "." + callbackName(n, parents)
			default:
				return true
			}
			counts[name]++
			if counts[name] > 1 {
				name += fmt.Sprintf("#%d", counts[name])
			}
			scan.functions[node] = name
			return true
		})
	}
	return scan.enclosingFunction(stack)
}

func (scan *sqlScan) enclosingFunction(stack []ast.Node) string {
	for _, parent := range slices.Backward(stack) {
		if name := scan.functions[parent]; name != "" {
			return name
		}
	}
	panic("missing SQL lexical scope")
}

// Use the result binding, callee and one-based argument position when
// available. Neither source positions nor the contents of the body contribute.
func callbackName(lit *ast.FuncLit, parents []ast.Node) string {
	var argument string
	var child ast.Expr = lit
	for _, node := range slices.Backward(parents) {
		switch n := node.(type) {
		case *ast.CallExpr:
			if i := slices.Index(n.Args, child); i >= 0 && argument == "" {
				argument = fmt.Sprintf("@%s[%d]", callbackSymbol(n.Fun), i+1)
			}
		case *ast.AssignStmt:
			if i := slices.Index(n.Rhs, child); i >= 0 {
				return callbackSymbol(n.Lhs[i]) + argument
			}
		case *ast.ValueSpec:
			if i := slices.Index(n.Values, child); i >= 0 {
				return n.Names[i].Name + argument
			}
		case *ast.KeyValueExpr:
			return callbackSymbol(n.Key) + argument
		}
		expr, ok := node.(ast.Expr)
		if !ok {
			break
		}
		child = expr
	}
	if argument != "" {
		return argument
	}
	return "<func>"
}

func callbackSymbol(expr ast.Expr) string {
	switch n := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return n.Name
	case *ast.SelectorExpr:
		return n.Sel.Name
	case *ast.IndexExpr:
		return callbackSymbol(n.X)
	case *ast.IndexListExpr:
		return callbackSymbol(n.X)
	}
	return "<func>"
}
