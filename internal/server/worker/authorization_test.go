package worker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

func TestAuthorizationWorkflowWorkerCatalogMatchesRunner(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "workflow.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewWorkflowRunner" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			var callback ast.Expr
			switch entry := node.(type) {
			case *ast.CallExpr:
				runner, ok := entry.Fun.(*ast.SelectorExpr)
				if ok && runner.Sel.Name == "Periodic" && len(entry.Args) == 3 {
					callback = entry.Args[2]
				}
			case *ast.KeyValueExpr:
				key, ok := entry.Key.(*ast.Ident)
				if ok && key.Name == "Run" {
					callback = entry.Value
				}
			}
			if callback == nil {
				return true
			}
			job, ok := callback.(*ast.SelectorExpr)
			if !ok || registered[job.Sel.Name] {
				t.Fatalf("invalid or duplicate workflow job callback at %v", callback.Pos())
			}
			registered[job.Sel.Name] = true
			return true
		})
	}
	catalogued := make(map[string]bool)
	for _, entry := range authz.WorkflowWorkerEntries() {
		if catalogued[entry.Method] || entry.Method == "" || entry.Boundary == "" {
			t.Fatalf("duplicate or incomplete workflow worker entry %q", entry.Method)
		}
		catalogued[entry.Method] = true
	}
	if len(registered) == 0 || !maps.Equal(registered, catalogued) {
		t.Fatalf("workflow runner differs from the authorization catalog\ncallbacks: %v\ncatalog: %v",
			slices.Sorted(maps.Keys(registered)), slices.Sorted(maps.Keys(catalogued)))
	}
}
