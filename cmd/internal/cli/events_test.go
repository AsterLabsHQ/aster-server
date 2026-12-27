package cli

import (
	"bytes"
	"errors"
	"testing"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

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
