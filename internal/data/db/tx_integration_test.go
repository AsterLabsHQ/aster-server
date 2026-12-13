package db_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func openIsolatedTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable PostgreSQL TxManager integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse ONES_TEST_DATABASE_URL: %v", err)
	}
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	schema := pgx.Identifier{"ones_platdb_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create temp schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop temp schema: %v", err)
		}
	})

	scopedCfg := cfg.Copy()
	if scopedCfg.RuntimeParams == nil {
		scopedCfg.RuntimeParams = make(map[string]string)
	}
	scopedCfg.RuntimeParams["search_path"] = schema + ",public"
	conn := stdlib.OpenDB(*scopedCfg)
	if err := platformdb.ApplyPoolConfig(conn, platformdb.PoolConfig{
		MaxOpenConns:    4,
		MaxIdleConns:    2,
		ConnMaxLifetime: 5 * time.Minute,
		ConnMaxIdleTime: time.Minute,
	}); err != nil {
		_ = conn.Close()
		t.Fatalf("apply pool config: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestTxManagerSavepointsSnapshotsAndRetryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	conn := openIsolatedTestDB(t, ctx)
	mgr := platformdb.NewTxManager(conn)
	if err := mgr.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	if _, err := conn.ExecContext(ctx, `CREATE TABLE tx_probe (id int PRIMARY KEY, label text NOT NULL)`); err != nil {
		t.Fatalf("create tx_probe: %v", err)
	}

	// 1. ReadWrite commits on nil and rolls back on error.
	if err := mgr.ReadWrite(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (1, 'committed')`)
		return err
	}); err != nil {
		t.Fatalf("ReadWrite commit failed: %v", err)
	}

	sentinel := errors.New("abort tx")
	err := mgr.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (2, 'rolled-back')`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("ReadWrite rollback returned %v, want %v", err, sentinel)
	}

	// 2. Nested Savepoints: outer write commits, middle write commits, inner error rolls back only inner write,
	//    and ErrRollbackSavepoint cleanly discards dry-run writes while returning nil.
	innerErr := errors.New("inner failure")
	if err := mgr.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (10, 'outer')`); err != nil {
			return err
		}
		if err := platformdb.WithSavepoint(ctx, tx, func() error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (11, 'middle')`); err != nil {
				return err
			}
			gotErr := platformdb.WithSavepoint(ctx, tx, func() error {
				if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (12, 'inner-fail')`); err != nil {
					return err
				}
				return innerErr
			})
			if !errors.Is(gotErr, innerErr) {
				t.Fatalf("nested savepoint returned %v, want %v", gotErr, innerErr)
			}
			return nil
		}); err != nil {
			return err
		}
		return platformdb.WithSavepoint(ctx, tx, func() error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (13, 'dry-run')`); err != nil {
				return err
			}
			return platformdb.ErrRollbackSavepoint
		})
	}); err != nil {
		t.Fatalf("nested savepoint transaction failed: %v", err)
	}

	// 3. ScanRows and ScanOptional verify exact persisted rows: 1, 10, 11.
	type probeRow struct {
		id    int
		label string
	}
	var got []probeRow
	if err := mgr.ReadOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, label FROM tx_probe ORDER BY id`)
		if err != nil {
			return err
		}
		got, err = platformdb.ScanRows(rows, func(r platformdb.RowScanner) (probeRow, error) {
			var item probeRow
			return item, r.Scan(&item.id, &item.label)
		})
		if err != nil {
			return err
		}
		_, found, err := platformdb.ScanOptional(tx.QueryRowContext(ctx, `SELECT label FROM tx_probe WHERE id = 999`), func(r platformdb.RowScanner) (string, error) {
			var label string
			return label, r.Scan(&label)
		})
		if err != nil || found {
			t.Fatalf("ScanOptional missing row = (%t, %v), want (false, nil)", found, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadOnly scan failed: %v", err)
	}
	if len(got) != 3 || got[0].id != 1 || got[1].id != 10 || got[2].id != 11 {
		t.Fatalf("unexpected persisted rows after savepoints: %+v", got)
	}

	// 4. ReadOnly uses REPEATABLE READ snapshot: concurrent commit is invisible inside the snapshot.
	if err := mgr.ReadOnly(ctx, func(tx *sql.Tx) error {
		var before int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tx_probe`).Scan(&before); err != nil {
			return err
		}
		if err := mgr.ReadWrite(ctx, func(other *sql.Tx) error {
			_, err := other.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (20, 'concurrent')`)
			return err
		}); err != nil {
			return err
		}
		var after int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tx_probe`).Scan(&after); err != nil {
			return err
		}
		if before != after {
			t.Fatalf("ReadOnly snapshot saw concurrent write: before=%d after=%d", before, after)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadOnly snapshot check failed: %v", err)
	}

	// 5. WithRetry retries transient PostgreSQL serialization errors (40001) and commits on success.
	attempts := 0
	var sleeps []time.Duration
	policy := platformdb.RetryPolicy{
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     5 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}
	if err := mgr.WithRetry(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, policy, func(tx *sql.Tx) error {
		attempts++
		if attempts < 3 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (30, 'transient')`); err != nil {
				return err
			}
			return &pgconn.PgError{Code: platformdb.SQLStateSerializationFailure}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tx_probe (id, label) VALUES (31, 'retried-ok')`)
		return err
	}); err != nil {
		t.Fatalf("WithRetry failed: %v", err)
	}
	if attempts != 3 || len(sleeps) != 2 {
		t.Fatalf("WithRetry attempts=%d sleeps=%v, want 3 attempts and 2 sleeps", attempts, sleeps)
	}
	var retriedCount, abandonedCount int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE id = 31), count(*) FILTER (WHERE id = 30) FROM tx_probe`).Scan(&retriedCount, &abandonedCount); err != nil {
		t.Fatal(err)
	}
	if retriedCount != 1 || abandonedCount != 0 {
		t.Fatalf("retry persistence mismatch: retried=%d abandoned=%d", retriedCount, abandonedCount)
	}
}
