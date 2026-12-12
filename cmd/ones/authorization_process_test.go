package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"testing"

	"ones.local/backend/internal/kernel/authz"
)

func TestAuthorizationProcessCatalogMatchesCommands(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "run" {
			continue
		}
		for _, statement := range fn.Body.List {
			swtch, ok := statement.(*ast.SwitchStmt)
			if !ok {
				continue
			}
			command, ok := swtch.Tag.(*ast.Ident)
			if !ok || command.Name != "command" {
				continue
			}
			for _, part := range swtch.Body.List {
				for _, entry := range part.(*ast.CaseClause).List {
					literal, ok := entry.(*ast.BasicLit)
					if !ok {
						t.Fatalf("nonliteral operator command at %v", entry.Pos())
					}
					name, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					registered[name] = true
				}
			}
			break
		}
	}
	catalogued := make(map[string]bool)
	for _, entry := range authz.ProcessEntries() {
		if catalogued[entry.Name] || entry.Class == "" || entry.Boundary == "" {
			t.Fatalf("duplicate or incomplete process entry %q", entry.Name)
		}
		catalogued[entry.Name] = true
	}
	if !maps.Equal(registered, catalogued) {
		t.Fatalf("operator commands differ from the authorization catalog\ncommands: %v\ncatalog: %v",
			slices.Sorted(maps.Keys(registered)), slices.Sorted(maps.Keys(catalogued)))
	}
	if len(registered) == 0 {
		t.Fatal("no process commands were checked")
	}
}

func TestAuthorizationWorkflowWorkerCatalogMatchesRunner(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "workflow_jobs.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "startWorkflowJobs" {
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
