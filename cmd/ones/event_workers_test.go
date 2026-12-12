package main

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
)

func TestEventWorkersHasNoLegacyStoreImport(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "event_workers.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range file.Imports {
		if strings.Contains(imp.Path.Value, "internal/store") {
			t.Fatalf("cmd/ones/event_workers.go must not import internal/store, found %s", imp.Path.Value)
		}
	}
}

func TestRebuildEventProjectionPropagatesNilDBError(t *testing.T) {
	var out bytes.Buffer
	err := rebuildEventProjection(t.Context(), events.NewService(nil), &out)
	if !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("rebuildEventProjection(nil) = %v, want ErrNilDB", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected no output on error, got %q", out.String())
	}
}
