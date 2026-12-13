package cli

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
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

func TestRebuildEventProjectionPropagatesNilDBError(t *testing.T) {
	var out bytes.Buffer
	err := rebuildEventProjection(t.Context(), outbox.NewService(nil), &out)
	if !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("rebuildEventProjection(nil) = %v, want ErrNilDB", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected no output on error, got %q", out.String())
	}
}
