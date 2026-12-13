package files_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

type cleanupStore struct {
	*bucket
	prefix string
	fail   bool
}

func (b *cleanupStore) DeleteDerived(_ context.Context, prefix string) error {
	b.prefix = prefix
	if b.fail {
		return errors.New("derived objects remain")
	}
	return nil
}

func TestDerivedChargeRetirementAndRefundOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.seal(t)
	b := &cleanupStore{bucket: f.b}
	f.Store = b
	prefix := files.DerivedPrefix(f.Tenant, f.Project, id)
	charge := func(bytes int64, rollback bool) error {
		return f.Write(ctx, func(tx *sql.Tx) error {
			if err := files.LockQuotaTx(ctx, tx, f.Tenant, f.Project); err != nil {
				return err
			}
			key, size, digest, err := files.SourceTx(ctx, tx, f.Tenant, f.Project, id)
			if err != nil {
				return err
			}
			if key != strings.Replace(strings.TrimSuffix(prefix, "/"), "/derived/", "/source/", 1) || size != 7 || digest != f.input.SHA256 {
				return errors.New("unexpected original metadata")
			}
			if err := files.ChargeDerivedTx(ctx, tx, f.Tenant, f.Project, id, bytes, 10); err != nil {
				return err
			}
			if rollback {
				return context.Canceled
			}
			return nil
		})
	}
	check := func(used, active, pending, charged int64) {
		t.Helper()
		f.quota(t, 0, used)
		var a, p, c int64
		err := f.db.QueryRowContext(ctx, `SELECT u.derived_bytes,u.cleanup_derived_bytes,q.derived_bytes FROM file_uploads u
 JOIN file_quotas q USING (tenant_id,project_id) WHERE u.id=$1`, id).Scan(&a, &p, &c)
		if err != nil || a != active || p != pending || c != charged {
			t.Fatalf("derived bytes active=%d pending=%d total=%d: %v", a, p, c, err)
		}
		for _, q := range f.Queues(f.db) {
			if q.Name == "file_reconcile" {
				if _, err := q.Run(ctx); err != nil {
					t.Fatalf("inconsistent derived accounting: %v", err)
				}
			}
		}
	}
	if err := charge(1, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("uncommitted source was readable", err)
	}
	if err := f.Write(ctx, func(tx *sql.Tx) error {
		return files.ConsumeVerifiedTx(ctx, tx, f.Tenant, f.Project, id, f.Member, "", "attachment")
	}); err != nil {
		t.Fatal(err)
	}
	if err := charge(5, true); !errors.Is(err, context.Canceled) {
		t.Fatal("rollback", err)
	}
	check(7, 0, 0, 0)
	if err := charge(6, false); err != nil {
		t.Fatal(err)
	}
	if err := charge(5, false); !errors.Is(err, files.ErrDerivedQuota) {
		t.Fatal("over quota", err)
	}
	check(7, 6, 0, 6)
	if err := charge(4, false); err != nil {
		t.Fatal(err)
	}
	check(7, 10, 0, 10)
	if err := f.Write(ctx, func(tx *sql.Tx) error { return files.RetireTx(ctx, tx, f.Tenant, f.Project, id) }); err != nil {
		t.Fatal(err)
	}
	if err := charge(1, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("retired source was readable", err)
	}
	check(7, 0, 10, 10)
	if ok, err := f.RunNext(ctx, f.db); ok || err != nil {
		t.Fatal("ignored download grace period", err)
	}
	f.exec(t, "UPDATE file_uploads SET delete_after=now() WHERE id=$1", id)
	b.fail = true
	if _, err := f.RunWithPolicy(ctx, f.db, jobs.Policy{RetryBase: time.Millisecond, MaxAttempts: 4}); err == nil || b.prefix != prefix {
		t.Fatal("failed to check the entire derived prefix", err)
	}
	check(7, 0, 10, 10)
	b.fail = false
	time.Sleep(10 * time.Millisecond)
	f.step(t)
	check(0, 0, 10, 0)
	if ok, err := f.RunNext(ctx, f.db); ok || err != nil {
		t.Fatal("repeated cleanup", err)
	}
}

func TestDerivedPrefixAndUnavailableStorage(t *testing.T) {
	if got := files.DerivedPrefix("a/b", "c/d", "id"); got != "files/YS9i/Yy9k/derived/id/" {
		t.Fatal(got)
	}
	ctx := t.Context()
	var c files.Client
	if _, err := c.OpenSource(ctx, "source"); err == nil {
		t.Fatal("source without store")
	}
	if err := c.PutDerived(ctx, "target", nil, 1, ""); err == nil {
		t.Fatal("write without store")
	}
	if _, err := c.OpenDerived(ctx, "target", 1, 1); err == nil {
		t.Fatal("read without store")
	}
	if _, err := c.SignDerived(ctx, "target", "image/png"); err == nil {
		t.Fatal("signature without store")
	}
	if err := c.DeleteDerived(ctx, "target/"); err == nil {
		t.Fatal("deletion without store")
	}
}
