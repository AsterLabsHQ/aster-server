package db

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

var errUnmanagedWriteTransaction = errors.New("db: commit batch requires a managed write transaction")

var commitBatchesByTx sync.Map // *sql.Tx -> *commitBatches

type commitBatches struct {
	mu      sync.Mutex
	sealed  bool
	values  map[any]any
	flushes []func(context.Context, *sql.Tx) error
}

// ManagedTx runs staged batches as the final statements before COMMIT.
// The embedded transaction is used to pass the same SQL transaction to collaborators.
type ManagedTx struct {
	*sql.Tx
	ctx     context.Context
	batches *commitBatches
}

// BeginManaged opens a transaction for callers that explicitly control when to commit.
func BeginManaged(ctx context.Context, conn *sql.DB, opts *sql.TxOptions) (*ManagedTx, error) {
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	managed := &ManagedTx{Tx: tx, ctx: ctx}
	if opts == nil || !opts.ReadOnly {
		managed.batches = &commitBatches{}
		commitBatchesByTx.Store(tx, managed.batches)
	}
	return managed, nil
}

func (tx *ManagedTx) Commit() error {
	if tx.batches == nil {
		return tx.Tx.Commit()
	}
	batches := tx.batches
	batches.mu.Lock()
	if batches.sealed {
		batches.mu.Unlock()
		return sql.ErrTxDone
	}
	batches.sealed = true
	flushes := batches.flushes
	batches.values = nil
	batches.flushes = nil
	batches.mu.Unlock()
	commitBatchesByTx.Delete(tx.Tx)
	defer tx.Tx.Rollback()
	for _, flush := range flushes {
		if err := flush(tx.ctx, tx.Tx); err != nil {
			return err
		}
	}
	return tx.Tx.Commit()
}

func (tx *ManagedTx) Rollback() error {
	if batches := tx.batches; batches != nil {
		batches.mu.Lock()
		batches.sealed = true
		batches.values = nil
		batches.flushes = nil
		batches.mu.Unlock()
		commitBatchesByTx.Delete(tx.Tx)
	}
	return tx.Tx.Rollback()
}

// CommitBatch groups values under one flush callback per managed transaction.
// Callbacks that stage references to SQL rows must re-read the surviving rows:
// the batch also contains references staged before a rollback to a savepoint.
type CommitBatch[T any] struct {
	flush func(context.Context, *sql.Tx, []T) error
}

func NewCommitBatch[T any](flush func(context.Context, *sql.Tx, []T) error) *CommitBatch[T] {
	return &CommitBatch[T]{flush: flush}
}

func (b *CommitBatch[T]) Add(tx *sql.Tx, value T) error {
	active, ok := commitBatchesByTx.Load(tx)
	if !ok {
		return errUnmanagedWriteTransaction
	}
	batches := active.(*commitBatches)
	batches.mu.Lock()
	defer batches.mu.Unlock()
	if batches.sealed {
		return sql.ErrTxDone
	}
	if batches.values == nil {
		batches.values = make(map[any]any)
	}
	values, ok := batches.values[b].(*[]T)
	if !ok {
		values = new([]T)
		batches.values[b] = values
		batches.flushes = append(batches.flushes, func(ctx context.Context, tx *sql.Tx) error {
			return b.flush(ctx, tx, *values)
		})
	}
	*values = append(*values, value)
	return nil
}
