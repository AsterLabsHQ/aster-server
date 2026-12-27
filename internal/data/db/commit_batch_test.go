package db_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestCommitBatchSavepoints(t *testing.T) {
	ctx := t.Context()
	conn := openIsolatedTestDB(t, ctx)
	managed, err := platformdb.BeginManaged(ctx, conn, nil)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	defer managed.Rollback()
	tx := managed.Tx

	var flushed [][]int
	batch := platformdb.NewCommitBatch(func(_ context.Context, _ *sql.Tx, values []int) error {
		flushed = append(flushed, values)
		return nil
	})
	discarded := platformdb.NewCommitBatch(func(context.Context, *sql.Tx, []string) error {
		return errors.New("discarded batch flushed")
	})
	var labels []string
	reused := platformdb.NewCommitBatch(func(_ context.Context, _ *sql.Tx, values []string) error {
		labels = append(labels, values...)
		return nil
	})
	must(batch.Add(tx, 1))
	sentinel := errors.New("reject outer")
	err = platformdb.WithSavepoint(ctx, tx, func() error {
		must(batch.Add(tx, 2))
		must(reused.Add(tx, "removed"))
		must(platformdb.WithSavepoint(ctx, tx, func() error {
			must(batch.Add(tx, 3))
			return discarded.Add(tx, "inner")
		}))
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("outer rollback returned %v", err)
	}

	must(batch.Add(tx, 4))
	must(reused.Add(tx, "kept"))
	must(platformdb.WithSavepoint(ctx, tx, func() error {
		must(batch.Add(tx, 5))
		must(reused.Add(tx, "removed again"))
		return platformdb.ErrRollbackSavepoint
	}))
	must(platformdb.WithSavepoint(ctx, tx, func() error {
		return batch.Add(tx, 6)
	}))

	func() {
		defer func() {
			if got := recover(); got != sentinel {
				t.Fatalf("panic = %v", got)
			}
		}()
		must(platformdb.WithSavepoint(ctx, tx, func() error {
			must(batch.Add(tx, 7))
			panic(sentinel)
		}))
	}()

	// Cancel only the savepoint context so the transaction can still commit.
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	err = platformdb.WithSavepoint(child, tx, func() error {
		must(batch.Add(tx, 8))
		cancel()
		return platformdb.ErrRollbackSavepoint
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("rollback returned %v", err)
	}
	must(batch.Add(tx, 9))
	must(managed.Commit())
	if !slices.Equal(labels, []string{"kept"}) {
		t.Fatalf("recreated batch flushed %v, want [kept]", labels)
	}
	if len(flushed) != 1 || !slices.Equal(flushed[0], []int{1, 4, 6, 9}) {
		t.Fatalf("flushed %v, want [[1 4 6 9]]", flushed)
	}
}
