package files_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

func TestFileSessionTTLAndLifecycleOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	checkDays := func(ttl time.Duration, want int) {
		t.Helper()
		var buf bytes.Buffer
		if err := files.WriteLifecycle(ctx, f.db, ttl, &buf); err != nil {
			t.Fatal(err)
		}
		var policy struct {
			Rules []struct {
				Status string
				Filter struct {
					Prefix string
					And    struct {
						Prefix string
						Tags   []struct{ Key, Value string }
					}
				}
				AbortIncompleteMultipartUpload struct{ DaysAfterInitiation int }
				Expiration                     struct{ Days int }
			}
		}
		if err := json.Unmarshal(buf.Bytes(), &policy); err != nil || len(policy.Rules) != 2 {
			t.Fatalf("invalid lifecycle %v: %s", err, buf.String())
		}
		a, b := policy.Rules[0], policy.Rules[1]
		tags := b.Filter.And.Tags
		if a.AbortIncompleteMultipartUpload.DaysAfterInitiation != want || b.Expiration.Days != want ||
			a.Status != "Enabled" || b.Status != "Enabled" || a.Filter.Prefix != "files/" ||
			a.Expiration.Days != 0 || b.Filter.And.Prefix != "files/" || len(tags) != 1 ||
			tags[0].Key != "aster-upload" || tags[0].Value != "pending" {
			t.Fatalf("want %d days: %s", want, buf.String())
		}
	}
	checkDays(24*time.Hour, 2)
	checkDays(24*time.Hour+time.Microsecond, 3)
	f.Limits.UploadTTL = 168 * time.Hour
	id := f.create(t)
	var created, expires time.Time
	err := f.db.QueryRowContext(ctx, `SELECT created_at,expires_at FROM file_uploads WHERE id=$1`, id).Scan(&created, &expires)
	if err != nil || expires.Sub(created) != 168*time.Hour {
		t.Fatalf("wrong TTL %v: %v", expires.Sub(created), err)
	}
	if _, err := f.db.ExecContext(ctx, `UPDATE file_uploads SET expires_at=expires_at+interval '1 microsecond' WHERE id=$1`, id); err == nil {
		t.Fatal("database allowed more than 168h")
	}
	f.Limits.UploadTTL = time.Hour
	replay, err := f.Create(ctx, f.input, "first")
	if err != nil || replay.ID != id || !replay.ExpiresAt.Equal(expires) {
		t.Fatalf("old expiry changed: %+v %v", replay, err)
	}
	checkDays(time.Hour, 8)
	if err := f.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	checkDays(time.Hour, 2)
}

type timingBucket struct {
	*bucket
	deadline time.Time
	lookups  int
	stall    bool
}

func (b *timingBucket) Verify(ctx context.Context, _ string, _ int64, known string) (string, error) {
	b.deadline, _ = ctx.Deadline()
	if b.stall {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return known, nil
}

func (b *timingBucket) ListUploads(ctx context.Context, key string) ([]string, error) {
	b.lookups++
	return b.bucket.ListUploads(ctx, key)
}

func TestFileReconcileUsesPersistedExpiryOnPostgres(t *testing.T) {
	f := newFixture(t)
	id := f.create(t)
	f.step(t)
	b := &timingBucket{bucket: f.b}
	f.Store = b
	for _, q := range f.Queues(f.db) {
		if q.Name != "file_reconcile" {
			continue
		}
		for _, age := range []int{6, 25} {
			f.exec(t, `UPDATE file_uploads SET created_at=now()-interval '160 hours',expires_at=now()-$2::int*interval '1 hour' WHERE id=$1`, id, age)
			if _, err := q.Run(t.Context()); err != nil || b.lookups != 1 {
				t.Fatalf("age %d hours: %v, %d lookups", age, err, b.lookups)
			}
		}
		return
	}
	t.Fatal("no reconciliation queue")
}

func (f *fixture) startVerification(t *testing.T, size int64) string {
	f.Limits.MaxBytes, f.Limits.ProjectBytes, f.input.SizeBytes = size, size, size
	id := f.create(t)
	f.exec(t, `UPDATE file_uploads SET state='verifying',sealed_parts='[]' WHERE id=$1`, id)
	return id
}

func TestFileVerifyDeadlineIsFixedAcrossRenewalsOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.startVerification(t, 7)
	store := jobs.NewStore(f.db, jobs.Policy{LeaseDuration: time.Hour})
	lease, renew, err := files.ClaimWithRenewal(ctx, f.db, store, "file_verify")
	if err != nil || lease == nil || time.Until(lease.LeasedUntil) > 35*time.Second {
		t.Fatalf("unbounded small verification: %+v %v", lease, err)
	}
	if err := renew(); err != nil {
		t.Fatal(err)
	}
	var next time.Time
	if err := f.db.QueryRowContext(ctx, `SELECT job_ready_at FROM file_uploads WHERE id=$1`, id).Scan(&next); err != nil || !next.Equal(lease.LeasedUntil) {
		t.Fatalf("sliding heartbeat: %v, %v %v", next, lease.LeasedUntil, err)
	}
}

func TestFileVerifyContextAndExpiryOnPostgres(t *testing.T) {
	for _, tc := range []struct {
		ttl, want time.Duration
	}{{24 * time.Hour, 5150 * time.Second}, {2 * time.Minute, 2 * time.Minute}} {
		f := newFixture(t)
		f.Limits.UploadTTL = tc.ttl
		f.Limits.VerifyMinBytesPerSecond = 5 << 20
		id := f.startVerification(t, 25<<30)
		f.Limits.UploadTTL = time.Minute
		b := &timingBucket{bucket: f.b}
		f.Store = b
		for _, q := range f.Queues(f.db) {
			if q.Name == "file_verify" {
				if q.AttemptTimeout < tc.want {
					t.Fatal("global worker timeout caps verification")
				}
				if ok, err := q.Run(t.Context()); !ok || err != nil {
					t.Fatalf("verify: %v %v", ok, err)
				}
			} else if q.AttemptTimeout != 0 {
				t.Fatalf("unrelated queue ceiling changed: %s", q.Name)
			}
		}
		u, err := f.Get(t.Context(), id)
		// The read ends before the lease to leave a live settlement window.
		until := b.deadline.Add(4 * time.Second)
		left := time.Until(until)
		if err != nil || u.State != "verified" || left > tc.want+time.Second || left < tc.want-5*time.Second ||
			(tc.want == tc.ttl && !until.Equal(u.ExpiresAt)) {
			t.Fatalf("verify deadline %v, expiry %v, wanted %v, got %v: %v", b.deadline, u.ExpiresAt, tc.want, left, err)
		}
	}
}

func TestFileVerifyTimeoutCountsAgainstRetryLimitOnPostgres(t *testing.T) {
	f := newFixture(t)
	id := f.startVerification(t, 7)
	b := &timingBucket{bucket: f.b, stall: true}
	f.Store = b
	policy := jobs.Policy{MaxAttempts: 2, RetryBase: time.Millisecond}
	for _, state := range []string{"verifying", "discarding"} {
		if state == "discarding" {
			time.Sleep(10 * policy.RetryBase)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		deadline, _ := ctx.Deadline()
		worked, err := f.RunWithPolicy(ctx, f.db, policy)
		cancel()
		if !worked || err == nil || !b.deadline.Before(deadline) {
			t.Fatalf("timeout failed to settle: worked=%v, read=%v, lease=%v, err=%v", worked, b.deadline, deadline, err)
		}
		u, err := f.Get(t.Context(), id)
		if err != nil || u.State != state || (state == "discarding" && u.FailureCode != "storage_failed") {
			t.Fatalf("expected %s after timeout, got %+v: %v", state, u, err)
		}
		f.quota(t, 7, 0)
	}
}
