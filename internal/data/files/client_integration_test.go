package files_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

type bucket struct {
	created, aborted, deleted int
	open, exists              bool
	afterOpen                 func()
	afterDelete               func()
	beforeList                func()
	failDelete                bool
	delayAbort                bool
	verifyErr                 error
	verified                  string // the digest that the last verification asked for
	inventory                 []filestore.Source
}

func (b *bucket) ScanSources(_ context.Context, visit func([]filestore.Source) error) error {
	return visit(b.inventory)
}

func (b *bucket) Create(context.Context, string) (string, error) {
	b.created++
	b.open = true
	if b.afterOpen != nil {
		b.afterOpen()
	}
	return "session", nil
}

func (b *bucket) ListUploads(context.Context, string) ([]string, error) {
	if b.open {
		return []string{"session"}, nil
	}
	return nil, nil
}

func (b *bucket) PresignPart(context.Context, string, string, filestorebiz.Part, time.Duration) (filestorebiz.SignedRequest, error) {
	return filestorebiz.SignedRequest{}, nil
}

func (b *bucket) PresignDownload(context.Context, string) (filestorebiz.SignedRequest, error) {
	panic("unreachable")
}

func (b *bucket) PresignPreview(context.Context, string, string) (filestorebiz.SignedRequest, error) {
	panic("unreachable")
}

func (b *bucket) ListParts(context.Context, string, string) ([]filestorebiz.Part, error) {
	if b.beforeList != nil {
		b.beforeList()
	}
	return []filestorebiz.Part{{Number: 1, SizeBytes: 7, ETag: "a", SHA256: strings.Repeat("a", 64)}}, nil
}

func (b *bucket) Complete(context.Context, string, string, []filestorebiz.Part) error {
	b.exists = true
	b.open = false
	return context.DeadlineExceeded // completed object with lost response
}

func (b *bucket) Abort(context.Context, string, string) error {
	b.aborted++
	if !b.delayAbort {
		b.open = false
	}
	return nil
}

func (b *bucket) Exists(context.Context, string) (bool, error) { return b.exists, nil }

func (b *bucket) Verify(_ context.Context, _ string, _ int64, known string) (string, error) {
	b.verified = known
	return strings.Repeat("a", 64), b.verifyErr
}

func (b *bucket) Delete(context.Context, string) error {
	b.deleted++
	if b.failDelete {
		return errors.New("transient")
	}
	b.exists = false
	if b.afterDelete != nil {
		b.afterDelete()
	}
	return nil
}

type fixture struct {
	files.Client
	db    *sql.DB
	b     *bucket
	input filesbiz.CreateInput
}

func newFixture(t *testing.T) *fixture {
	db := pgfixture.Open(t, t.Context())
	b := &bucket{}
	c := files.Client{Store: b, Limits: filesbiz.Limits{MaxBytes: 7, ProjectBytes: 7}}
	if err := db.QueryRowContext(t.Context(), `SELECT tenant_id,project_id,member_id FROM project_members LIMIT 1`).Scan(&c.Tenant, &c.Project, &c.Member); err != nil {
		t.Fatal(err)
	}
	c.Write = func(ctx context.Context, fn func(*sql.Tx) error) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = fn(tx); err != nil {
			return err
		}
		return tx.Commit()
	}
	return &fixture{c, db, b, filesbiz.CreateInput{FileName: "shot.mov", SizeBytes: 7, SHA256: strings.Repeat("a", 64)}}
}

func (f *fixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) quota(t *testing.T, reserved, used int64) {
	t.Helper()
	var r, u int64
	err := f.db.QueryRowContext(t.Context(), `SELECT reserved_bytes,used_bytes FROM file_quotas WHERE tenant_id=$1 AND project_id=$2`, f.Tenant, f.Project).Scan(&r, &u)
	if err != nil || r != reserved || u != used {
		t.Fatalf("quota (%d,%d), want (%d,%d): %v", r, u, reserved, used, err)
	}
}

func (f *fixture) step(t *testing.T) {
	t.Helper()
	if ok, err := f.RunNext(t.Context(), f.db); !ok || err != nil {
		t.Fatalf("step=%v: %v", ok, err)
	}
}

func (f *fixture) create(t *testing.T) string {
	t.Helper()
	u, err := f.Create(t.Context(), f.input, "first")
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func (f *fixture) stageDue(t *testing.T, id, state string) time.Time {
	t.Helper()
	var due time.Time
	if err := f.db.QueryRowContext(t.Context(), `SELECT stage_due_at FROM file_uploads WHERE id=$1 AND state=$2 AND stage_due_at<=clock_timestamp()`, id, state).Scan(&due); err != nil {
		t.Fatalf("%s stage not due: %v", state, err)
	}
	return due
}

func assertCode(t *testing.T, err error, want string) {
	t.Helper()
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("want %s, got %v", want, err)
	}
}

func TestFileQuotaAdmissionAndReplayOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	type result struct {
		u   filesbiz.Upload
		key string
		err error
	}
	ch := make(chan result, 2)
	for _, k := range []string{"one", "two"} {
		go func() { u, err := f.Create(ctx, f.input, k); ch <- result{u, k, err} }()
	}
	a, b := <-ch, <-ch
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil {
		t.Fatal(a.err)
	}
	assertCode(t, b.err, "quota_exceeded")
	f.quota(t, 7, 0)
	f.Limits = filesbiz.Limits{MaxBytes: 1, ProjectBytes: 1}
	replay, err := f.Create(ctx, f.input, a.key)
	if err != nil || replay.ID != a.u.ID {
		t.Fatalf("replay after lowering quota: %v", err)
	}
	_, err = f.Create(ctx, f.input, b.key)
	assertCode(t, err, "file_too_large")
	changed := f.input
	changed.FileName = "new.mov"
	_, err = f.Create(ctx, changed, a.key)
	assertCode(t, err, "idempotency_conflict")
	other := f.Client
	other.Member = "another"
	_, err = other.Get(ctx, replay.ID)
	assertCode(t, err, "upload_not_found")
	f.step(t)
	f.quota(t, 7, 0)
}

func TestFileLostLeaseAndCanceledOpenOnPostgres(t *testing.T) {
	for _, lose := range []bool{false, true} {
		f := newFixture(t)
		ctx := t.Context()
		id := f.create(t)
		f.b.afterOpen = func() {
			if lose {
				time.Sleep(100 * time.Millisecond) // exceed the short policy's lease
				return
			}
			if err := f.Cancel(ctx, id); err != nil {
				t.Fatal(err)
			}
			if ok, err := f.RunNext(ctx, f.db); ok || err != nil {
				t.Fatalf("GC overtook opening lease: %v", err)
			}
		}
		if lose {
			if _, err := f.RunWithPolicy(ctx, f.db, jobs.Policy{LeaseDuration: 50 * time.Millisecond}); !errors.Is(err, jobs.ErrLeaseLost) {
				t.Fatalf("unfenced completion: %v", err)
			}
			f.step(t) // recover the original multipart ID
			if err := f.Cancel(ctx, id); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := f.RunNext(ctx, f.db); !errors.Is(err, jobs.ErrLeaseLost) {
				t.Fatalf("canceled open settled: %v", err)
			}
			f.exec(t, `UPDATE file_uploads SET delete_after=now() WHERE id=$1`, id)
		}
		f.quota(t, 7, 0)
		f.step(t)
		if f.b.created != 1 || f.b.open || f.b.aborted != 1 || f.b.deleted != 1 {
			t.Fatalf("orphaned or recreated MPU: %+v", f.b)
		}
		f.quota(t, 0, 0)
	}
}

func (f *fixture) seal(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	id := f.create(t)
	f.step(t)
	p := []filesbiz.PartInput{{Number: 1, SHA256: strings.Repeat("a", 64)}}
	if _, err := f.Sign(ctx, id, p); err != nil {
		t.Fatal(err)
	}
	p[0].SHA256 = strings.Repeat("b", 64)
	_, err := f.Sign(ctx, id, p)
	assertCode(t, err, "upload_state_conflict")
	manifest := []filesbiz.CompletedPart{{Number: 1, ETag: "a"}}
	// Give each transition a distinct previous timestamp even on coarse clocks.
	ageStage := func() time.Time {
		t.Helper()
		var now time.Time
		if err := f.db.QueryRowContext(ctx, `UPDATE file_uploads SET stage_due_at=now()-interval '1 hour' WHERE id=$1 RETURNING clock_timestamp()`, id).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	beforeSeal := ageStage()
	if _, err = f.Complete(ctx, id, manifest); err != nil {
		t.Fatal(err)
	}
	if f.stageDue(t, id, "sealing").Before(beforeSeal) {
		t.Fatal("sealing inherited the previous stage's due time")
	}
	beforeVerify := ageStage()
	f.step(t)
	verifying := f.stageDue(t, id, "verifying")
	if verifying.Before(beforeVerify) {
		t.Fatal("verifying inherited the previous stage's due time")
	}
	u, err := f.Complete(ctx, id, manifest)
	if err != nil || u.State != "verifying" {
		t.Fatalf("lost completion response: %v, %s", err, u.State)
	}
	if !f.stageDue(t, id, "verifying").Equal(verifying) {
		t.Fatal("completion replay reset verification due time")
	}
	manifest[0].ETag = "b"
	_, err = f.Complete(ctx, id, manifest)
	assertCode(t, err, "upload_state_conflict")
	f.step(t)
	return id
}

func TestFileCleanupRetriesAndExpiryOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.b.verifyErr = filestorebiz.ErrIntegrityMismatch
	id := f.seal(t)
	u, err := f.Get(ctx, id)
	if err != nil || u.State != "discarding" || u.FailureCode != "integrity_mismatch" {
		t.Fatalf("unexpected failure state: %+v %v", u, err)
	}
	f.b.failDelete = true
	if _, err = f.RunWithPolicy(ctx, f.db, jobs.Policy{RetryBase: time.Millisecond, MaxAttempts: 4}); err == nil {
		t.Fatal("failed deletion reported as success")
	}
	f.quota(t, 7, 0)
	f.b.failDelete = false
	time.Sleep(10 * time.Millisecond)
	f.step(t)
	f.quota(t, 0, 0)
	if f.b.exists || f.b.deleted != 2 {
		t.Fatal("deletion not retried")
	}
	u, err = f.Create(ctx, f.input, "expired")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE file_uploads SET created_at=now()-interval '25 hours',expires_at=now()-interval '1 hour' WHERE id=$1`, u.ID)
	f.step(t)
	f.quota(t, 7, 0)
	f.step(t)
	f.quota(t, 0, 0)
	if ok, err := f.RunNext(ctx, f.db); ok || err != nil {
		t.Fatalf("unexpected repeated refund: %v", err)
	}
}

func TestFileResumeWhileSigningOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.create(t)
	f.step(t)
	f.b.beforeList = func() {
		if _, err := f.Sign(ctx, id, []filesbiz.PartInput{{Number: 1, SHA256: f.input.SHA256}}); err != nil {
			t.Fatal(err)
		}
	}
	u, err := f.Get(ctx, id)
	if err != nil || len(u.Parts) != 1 || len(u.MissingParts) != 0 {
		t.Fatalf("inconsistent concurrent list: %+v, %v", u, err)
	}
	f.b.beforeList = func() {
		if err := f.Cancel(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	u, err = f.Get(ctx, id)
	if err != nil || u.State != "discarding" || len(u.Parts) != 0 {
		t.Fatalf("stale parts after cancellation: %+v, %v", u, err)
	}
}

func TestFileCleanupDeadLetterKeepsChargeOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.create(t)
	f.step(t)
	f.b.delayAbort = true
	if err := f.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if _, err := f.RunWithPolicy(ctx, f.db, jobs.Policy{RetryBase: time.Millisecond, MaxAttempts: 4}); err == nil {
			t.Fatal("unconfirmed abort settled successfully")
		}
		f.quota(t, 7, 0)
		var ready sql.NullTime
		if err := f.db.QueryRowContext(ctx, `SELECT job_ready_at FROM file_uploads WHERE id=$1`, id).Scan(&ready); err != nil || ready.Valid != (i < 3) {
			t.Fatalf("unexpected retry after failure %d: %v %v", i+1, ready, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := f.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if lease := f.probe(t, id, "file_gc"); lease != nil {
		t.Fatal("GC dead letter was cleared")
	}
	if worked, err := f.RunNext(ctx, f.db); worked || err != nil {
		t.Fatal("retried a dead letter")
	}
	u, err := f.Get(ctx, id)
	if err != nil || u.State != "discarding" || !f.b.open || f.b.deleted != 0 {
		t.Fatalf("lost cleanup responsibility: %s %v", u.State, err)
	}
	f.quota(t, 7, 0)
}

func TestFileInventoryOnlyRemovesKnownOrphansOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.create(t)
	f.step(t)
	var key string
	if err := f.db.QueryRowContext(ctx, `SELECT object_key FROM file_uploads WHERE id=$1`, id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	var run func(context.Context) (bool, error)
	for _, q := range f.Queues(f.db) {
		if q.Name == "file_reconcile" {
			run = q.Run
		}
	}
	if run == nil {
		t.Fatal("missing inventory job")
	}
	f.b.inventory = []filestore.Source{{Key: "old-database"}, {Key: "old-database", MPU: "orphan"}}
	if _, err := run(ctx); err == nil || f.b.deleted != 0 || f.b.aborted != 0 {
		t.Fatalf("unowned or active file was modified: %v", err)
	}
	if err := f.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	f.step(t)
	f.quota(t, 0, 0)
	// A delayed completion and an unlisted MPU appear after the GC refund.
	f.b.inventory = []filestore.Source{{Key: key}}
	f.b.afterDelete = func() {
		f.b.afterDelete = nil
		if _, err := run(ctx); err != nil {
			t.Fatal(err)
		}
		if f.b.deleted != 2 {
			t.Fatal("another reconciler overtook a live cleanup")
		}
	}
	f.b.exists = true
	f.b.open = true
	if _, err := run(ctx); err != nil || f.b.deleted != 2 || f.b.aborted != 2 || f.b.open || f.b.exists {
		t.Fatalf("late writes: %+v, %v", f.b, err)
	}
	f.quota(t, 0, 0)
	f.exec(t, `UPDATE file_quotas SET reserved_bytes=1 WHERE tenant_id=$1 AND project_id=$2`, f.Tenant, f.Project)
	f.b.inventory = nil
	if _, err := run(ctx); err == nil {
		t.Fatal("undetected quota discrepancy")
	}
	f.quota(t, 1, 0)
}

func TestFileConsumeOnceOnPostgres(t *testing.T) {
	f := newFixture(t)
	id := f.seal(t)
	ctx := t.Context()
	consume := func(tx *sql.Tx) error {
		return files.ConsumeVerifiedTx(ctx, tx, f.Tenant, f.Project, id, f.Member, "", "attachment")
	}
	result := make(chan error, 2)
	for range 2 {
		go func() { result <- f.Write(ctx, consume) }()
	}
	a, b := <-result, <-result
	if a != nil {
		a, b = b, a
	}
	if a != nil {
		t.Fatalf("double consumption: %v, %v", a, b)
	}
	assertCode(t, b, "upload_consumed")
	if err := f.Write(ctx, func(tx *sql.Tx) error {
		return files.ConsumeVerifiedTx(ctx, tx, f.Tenant, f.Project, id, "other", "", "attachment")
	}); !errors.Is(err, files.ErrNotClaimable) {
		t.Fatalf("leaked file consumption: %v", err)
	}
	assertCode(t, f.Cancel(ctx, id), "upload_state_conflict")
	f.quota(t, 0, 7)
}

func TestFileDigestComputedByVerificationOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	digest := f.input.SHA256
	f.input.SHA256 = "not a digest"
	_, err := f.Create(ctx, f.input, "first")
	assertCode(t, err, "invalid_file_sha256")
	f.input.SHA256, f.b.verified = "", "untouched"
	id := f.seal(t)
	u, err := f.Create(ctx, f.input, "first")
	if err != nil || u.ID != id || u.State != "verified" || u.SHA256 != digest || f.b.verified != "" {
		t.Fatalf("replay after verification: %+v, bucket got %q: %v", u, f.b.verified, err)
	}
	f.input.SHA256 = strings.Repeat("b", 64)
	_, err = f.Create(ctx, f.input, "first")
	assertCode(t, err, "idempotency_conflict")
}

// Probe through the job store in a transaction which never publishes a claim.
func (f *fixture) probe(t *testing.T, id, queue string) *jobs.Lease {
	t.Helper()
	ctx := t.Context()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	lease, err := jobs.NewStore(f.db, jobs.Policy{}).ClaimTx(ctx, tx, jobs.Key{Queue: queue, TenantID: f.Tenant, ScopeID: f.Project, ID: id}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func TestFileClaimDeadlineAndCancellationRollbackOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.create(t)
	var deadline, created time.Time
	if err := f.db.QueryRowContext(ctx, `UPDATE file_uploads SET expires_at=clock_timestamp()+interval '20 seconds' WHERE id=$1 RETURNING expires_at,created_at`, id).Scan(&deadline, &created); err != nil {
		t.Fatal(err)
	}
	if !f.stageDue(t, id, "opening").Equal(created) {
		t.Fatal("opening not due at creation")
	}
	store := jobs.NewStore(f.db, jobs.Policy{})
	lease, renew, err := files.ClaimWithRenewal(ctx, f.db, store, "file_open")
	if err != nil || lease == nil || !lease.LeasedUntil.Equal(deadline) {
		t.Fatalf("uncapped claim: %+v %v", lease, err)
	}
	if !f.stageDue(t, id, "opening").Equal(created) {
		t.Fatal("claim reset opening due time")
	}
	if err := renew(); err != nil {
		t.Fatal(err)
	}
	if !f.stageDue(t, id, "opening").Equal(created) {
		t.Fatal("renewal reset opening due time")
	}
	var ready time.Time
	if err := f.db.QueryRowContext(ctx, `SELECT job_ready_at FROM file_uploads WHERE id=$1`, id).Scan(&ready); err != nil || !ready.Equal(deadline) {
		t.Fatalf("uncapped renewal: %v %v", ready, err)
	}
	rollback := errors.New("rollback")
	client := f.Client
	client.Write = func(ctx context.Context, fn func(*sql.Tx) error) error {
		return f.Write(ctx, func(tx *sql.Tx) error {
			if err := fn(tx); err != nil {
				return err
			}
			return rollback
		})
	}
	if err := client.Cancel(ctx, id); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := renew(); err != nil {
		t.Fatalf("rolled-back cancel revoked owner: %v", err)
	}
	if err := f.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := renew(); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("canceled owner renewed: %v", err)
	}
	if f.probe(t, id, "file_open") == nil {
		t.Fatal("canceled upload retained an active lease")
	}
	if claim, _, err := files.ClaimWithRenewal(ctx, f.db, store, "file_open"); err != nil || claim != nil {
		t.Fatalf("revived canceled generation: %v", err)
	}
}

func TestFileExpirySettlesRetriesOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.create(t)
	store := jobs.NewStore(f.db, jobs.Policy{})
	lease, _, err := files.ClaimWithRenewal(ctx, f.db, store, "file_open")
	if err != nil || lease == nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.Fail(ctx, lease, "storage_error"); err != nil {
		t.Fatal(err)
	}
	if f.probe(t, id, "file_open") != nil {
		t.Fatal("missing backoff")
	}
	f.exec(t, `UPDATE file_uploads SET created_at=now()-interval '25 hours', expires_at=now()-interval '1 hour' WHERE id=$1`, id)
	f.step(t)
	if lease := f.probe(t, id, "file_open"); lease == nil || lease.Attempts != 0 {
		t.Fatal("expired upload retained tokenless retry")
	}
	u, err := f.Get(ctx, id)
	if err != nil || u.State != "discarding" || u.FailureCode != "expired" {
		t.Fatalf("expiry state: %+v %v", u, err)
	}
	f.quota(t, 7, 0)
}

func TestFileGCLostLeaseRollsBackRefundOnPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.create(t)
	if err := f.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	f.b.afterDelete = func() { time.Sleep(100 * time.Millisecond) }
	if _, err := f.RunWithPolicy(ctx, f.db, jobs.Policy{LeaseDuration: 50 * time.Millisecond}); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale GC settled: %v", err)
	}
	f.quota(t, 7, 0)
	f.b.afterDelete = nil
	f.step(t)
	f.quota(t, 0, 0)
}
