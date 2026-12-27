package db_test

import (
	"testing"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestSavepointUnmanagedTransaction(t *testing.T) {
	ctx := t.Context()
	conn := openIsolatedTestDB(t, ctx)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := platformdb.WithSavepoint(ctx, tx, func() error {
		if _, err := tx.ExecContext(ctx, "SELECT 1/0"); err == nil {
			t.Fatal("expected division by zero")
		}
		return platformdb.ErrRollbackSavepoint
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
}
