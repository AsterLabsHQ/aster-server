// Package queues reads worker backlog in a shared snapshot. Each service
// supplies its own reader so importing the package grants no other queue reads.
package queues

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

type Reader func(context.Context, *Snapshot) error

type Snapshot struct {
	Tx        *sql.Tx
	At        time.Time
	Tenants   []string
	remaining []string
	samples   []telemetry.WorkerBacklogSample
}

// Observe shares a read-only snapshot and database clock across selected queues.
func Observe(ctx context.Context, db *sql.DB, names, tenants []string, readers ...Reader) ([]telemetry.WorkerBacklogSample, error) {
	if len(names) == 0 {
		return nil, nil
	}
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("duplicate backlog queue %q", name)
		}
	}
	// Avoid registering or recording transaction instruments from inside OTel collection.
	tx, err := platformdb.BeginManaged(ctx, db, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s := Snapshot{Tx: tx.Tx, Tenants: tenants, remaining: slices.Clone(names)}
	if err := tx.QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&s.At); err != nil {
		return nil, err
	}
	for _, read := range readers {
		if err := read(ctx, &s); err != nil {
			return nil, err
		}
	}
	if len(s.remaining) > 0 {
		return nil, fmt.Errorf("unknown backlog queue %q", s.remaining[0])
	}
	return s.samples, nil
}

// Take returns the selected subset of a reader's queues, once per snapshot.
func (s *Snapshot) Take(names ...string) []string {
	var selected []string
	for _, name := range names {
		if i := slices.Index(s.remaining, name); i >= 0 {
			selected = append(selected, name)
			s.remaining = slices.Delete(s.remaining, i, i+1)
		}
	}
	return selected
}

func (s *Snapshot) Collect(rows *sql.Rows, err error) error {
	if err != nil {
		return err
	}
	batch, err := platformdb.ScanRows(rows, scanSample)
	if err != nil {
		return err
	}
	s.samples = append(s.samples, batch...)
	return nil
}

func scanSample(row platformdb.RowScanner) (telemetry.WorkerBacklogSample, error) {
	var sample telemetry.WorkerBacklogSample
	err := row.Scan(&sample.Queue, &sample.TenantSlot, &sample.State, &sample.Count, &sample.OldestDueAgeSeconds)
	return sample, err
}
