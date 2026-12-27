package cli

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestEventWorkersHasNoLegacyStoreImport(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "events.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range file.Imports {
		if strings.Contains(imp.Path.Value, "internal/store") {
			t.Fatalf("cmd/internal/cli/events.go must not import internal/store, found %s", imp.Path.Value)
		}
	}
}
