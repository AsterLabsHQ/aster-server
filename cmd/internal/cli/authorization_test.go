package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

func TestAuthorizationProcessCatalogMatchesCommands(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "commands.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "parseCommand" {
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
