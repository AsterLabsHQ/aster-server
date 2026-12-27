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

func TestTxCacheLifetime(t *testing.T) {
	ctx := t.Context()
	conn := openIsolatedTestDB(t, ctx)
	var cache platformdb.TxCache[string, int]
	for _, commit := range []bool{true, false} {
		managed, err := platformdb.BeginManaged(ctx, conn, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer managed.Rollback()
		tx := managed.Tx
		check := func(want int, present bool) {
			t.Helper()
			if got, ok := cache.Get(tx, "type"); got != want || ok != present {
				t.Fatalf("cached value (%d,%t), want (%d,%t)", got, ok, want, present)
			}
		}
		check(0, false)
		cache.Put(tx, "type", 1)
		check(1, true)
		cache.Put(tx, "other", 4)
		cache.Invalidate(tx, func(key string) bool { return key == "type" })
		if value, ok := cache.Get(tx, "other"); !ok || value != 4 {
			t.Fatal("unrelated entry invalidated")
		}
		check(0, false)
		if err := platformdb.WithSavepoint(ctx, tx, func() error {
			cache.Put(tx, "type", 2)
			return platformdb.ErrRollbackSavepoint
		}); err != nil {
			t.Fatal(err)
		}
		check(0, false)
		cache.Put(tx, "type", 3)
		if commit {
			err = managed.Commit()
		} else {
			err = managed.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		check(0, false)
	}
}
