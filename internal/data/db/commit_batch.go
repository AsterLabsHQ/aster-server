package db

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"sync"
)

var errUnmanagedWriteTransaction = errors.New("db: commit batch requires a managed write transaction")

var commitBatchesByTx sync.Map

// *sql.Tx -> *commitBatches
type commitBatches struct {
	mu      sync.Mutex
	sealed  bool
	values  map[any]stagedBatch
	cache   map[any]any
	flushes []func(context.Context, *sql.Tx) error
}

type stagedBatch interface {
	length() int
	truncate(int)
}

type batchValues[T any] []T

func (v *batchValues[T]) length() int { return len(*v) }

func (v *batchValues[T]) truncate(n int) {
	if len(*v) > n {
		*v = slices.Clone((*v)[:n])
	}
}

func checkpointBatches(tx *sql.Tx) func() {
	active, ok := commitBatchesByTx.Load(tx)
	if !ok {
		return func() {}
	}
	b := active.(*commitBatches)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed {
		return func() {}
	}
	flushCount := len(b.flushes)
	lengths := make(map[any]int, len(b.values))
	for key, values := range b.values {
		lengths[key] = values.length()
	}
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.sealed {
			return
		}
		b.cache = nil
		for key, values := range b.values {
			if n, ok := lengths[key]; ok {
				values.truncate(n)
			} else {
				delete(b.values, key)
			}
		}
		clear(b.flushes[flushCount:])
		b.flushes = b.flushes[:flushCount:flushCount]
	}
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
	batches.cache = nil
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
		batches.cache = nil
		batches.values = nil
		batches.flushes = nil
		batches.mu.Unlock()
		commitBatchesByTx.Delete(tx.Tx)
	}
	return tx.Tx.Rollback()
}

// CommitBatch groups values under one flush callback per managed transaction.
// Rolling back a savepoint discards values staged since it was created.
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
		batches.values = make(map[any]stagedBatch)
	}
	values, ok := batches.values[b].(*batchValues[T])
	if !ok {
		values = new(batchValues[T])
		batches.values[b] = values
		batches.flushes = append(batches.flushes, func(ctx context.Context, tx *sql.Tx) error {
			return b.flush(ctx, tx, *values)
		})
	}
	*values = append(*values, value)
	return nil
}

// TxCache stores immutable query results in a managed write transaction.
// Entries are discarded on savepoint rollback, commit or rollback. The owner
// invalidates them when writing the tables behind the query.
type TxCache[K comparable, V any] struct {
	// Each cache has a distinct address even when K and V are identical.
	_ byte
}

func (c *TxCache[K, V]) Get(tx *sql.Tx, key K) (V, bool) {
	var zero V
	active, ok := commitBatchesByTx.Load(tx)
	if !ok {
		return zero, false
	}
	b := active.(*commitBatches)
	b.mu.Lock()
	defer b.mu.Unlock()
	values, _ := b.cache[c].(map[K]V)
	value, found := values[key]
	return value, found
}

func (c *TxCache[K, V]) Put(tx *sql.Tx, key K, value V) {
	active, ok := commitBatchesByTx.Load(tx)
	if !ok {
		return
	}
	b := active.(*commitBatches)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed {
		return
	}
	if b.cache == nil {
		b.cache = make(map[any]any)
	}
	values, ok := b.cache[c].(map[K]V)
	if !ok {
		values = make(map[K]V)
		b.cache[c] = values
	}
	values[key] = value
}

func (c *TxCache[K, V]) Invalidate(tx *sql.Tx, match func(K) bool) {
	if active, ok := commitBatchesByTx.Load(tx); ok {
		b := active.(*commitBatches)
		b.mu.Lock()
		defer b.mu.Unlock()
		values, _ := b.cache[c].(map[K]V)
		maps.DeleteFunc(values, func(k K, _ V) bool { return match(k) })
	}
}
