package files

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

type task struct {
	deadline                                            time.Time
	tenant, project, id, state, queue, key, mpu, digest string
	size, revision                                      int64
	used                                                bool
	manifest                                            []byte
}

const candidateSQL = `SELECT u.tenant_id,u.project_id,u.id,u.state,q.queue,u.object_key,COALESCE(u.mpu_id,''),
 u.size_bytes,COALESCE(encode(u.sha256,'hex'),''),u.revision,u.sealed_parts,u.expires_at,u.charge='used',clock_timestamp()
 FROM file_uploads u
 CROSS JOIN LATERAL (SELECT CASE
   WHEN u.state='discarding' THEN 'file_gc'
   WHEN u.expires_at<=statement_timestamp() THEN 'file_expire'
   WHEN u.state='opening' THEN 'file_open'
   WHEN u.state='sealing' THEN 'file_seal'
   WHEN u.state='verifying' THEN 'file_verify' END AS queue) q
 WHERE u.state NOT IN ('committed','discarded') AND q.queue IS NOT NULL AND ($1='' OR q.queue=$1)
 AND (q.queue='file_expire' OR u.job_ready_at<=statement_timestamp())
 AND (u.state<>'discarding' OR u.delete_after<=statement_timestamp())
 ORDER BY u.created_at,u.id LIMIT 1 FOR UPDATE OF u SKIP LOCKED`

func (t *task) jobKey() jobs.Key {
	return jobs.Key{Queue: t.queue, TenantID: t.tenant, ScopeID: t.project, ID: t.id}
}

// The caller holds the upload row. One UUID never re-enters a stage. Closing
// a generation also settles tokenless retries, while retaining any dead letters.
// GC is a different generation and must be allowed to retry until confirmed.
func discardTx(ctx context.Context, tx *sql.Tx, tenant, project, id, reason, current string) error {
	_, err := tx.ExecContext(ctx, `UPDATE file_uploads SET state='discarding',failure_code=$4,
 delete_after=greatest(delete_after,clock_timestamp()),job_ready_at=clock_timestamp(),revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, project, id, reason)
	if err != nil {
		return err
	}
	for _, q := range []string{"file_open", "file_seal", "file_verify", "file_expire"} {
		if q == current {
			continue
		} // the worker must fence its own result
		if err := jobs.SettleTx(ctx, tx, jobs.Key{Queue: q, TenantID: tenant, ScopeID: project, ID: id}); err != nil {
			return err
		}
	}
	return nil
}

// job_ready_at is a polling hint derived exclusively from jobs results.
// ClaimTx remains authoritative. Record a deletion grace period before any
// Create or Complete can leave this process, even if cancellation wins later.
func (t *task) schedule(ctx context.Context, tx *sql.Tx, ready *time.Time, starting bool) error {
	_, err := tx.ExecContext(ctx, `UPDATE file_uploads SET job_ready_at=$4,
 delete_after=CASE WHEN $5 AND state IN ('opening','sealing') THEN clock_timestamp()+interval '2 minutes' ELSE delete_after END
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, t.tenant, t.project, t.id, ready, starting)
	return err
}

const maxUploadTTL = 7 * 24 * time.Hour

// Round up to whole seconds. Saturate before multiplying: at one byte/s,
// the largest accepted file would overflow a nanosecond duration.
func verifyBudget(size, bytesPerSecond int64) time.Duration {
	const margin = 30 * time.Second
	seconds := 1 + (size-1)/bytesPerSecond
	if seconds >= int64((maxUploadTTL-margin)/time.Second) {
		return maxUploadTTL
	}
	return time.Duration(seconds)*time.Second + margin
}

func (t *task) claim(ctx context.Context, db *sql.DB, store *jobs.Store, queue string, limits filesbiz.Limits) (*jobs.Lease, error) {
	parentDeadline, bounded := ctx.Deadline()
	ctx, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	if queue == "file_verify" {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, 10*time.Second)
		defer stop()
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var started time.Time
	err = tx.QueryRowContext(ctx, candidateSQL, queue).Scan(&t.tenant, &t.project, &t.id, &t.state, &t.queue, &t.key, &t.mpu,
		&t.size, &t.digest, &t.revision, &t.manifest, &t.deadline, &t.used, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch t.queue {
	case "file_expire", "file_gc":
		t.deadline = time.Time{}
	case "file_verify":
		end := started.Add(verifyBudget(t.size, limits.Defaults().VerifyMinBytesPerSecond))
		if bounded && parentDeadline.Before(end) {
			end = parentDeadline
		}
		if end.Before(t.deadline) {
			t.deadline = end
		}
	}
	lease, err := store.ClaimTx(ctx, tx, t.jobKey(), t.deadline)
	if err != nil || lease == nil {
		return nil, err
	}
	if t.queue == "file_expire" {
		if err := discardTx(ctx, tx, t.tenant, t.project, t.id, "expired", t.queue); err != nil {
			return nil, err
		}
		if err := store.Complete(ctx, tx, lease); err != nil {
			return nil, err
		}
	} else if err := t.schedule(ctx, tx, &lease.LeasedUntil, true); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return lease, nil
}

func (t *task) renew(ctx context.Context, db *sql.DB, store *jobs.Store, lease *jobs.Lease) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var expires time.Time
	err = tx.QueryRowContext(ctx, `SELECT expires_at FROM file_uploads
 WHERE (tenant_id,project_id,id,state,revision)=($1,$2,$3,$4,$5) FOR UPDATE`, t.tenant, t.project, t.id, t.state, t.revision).Scan(&expires)
	if errors.Is(err, sql.ErrNoRows) {
		return jobs.ErrLeaseLost
	}
	if err != nil {
		return err
	}
	if t.queue == "file_gc" {
		expires = time.Time{}
	} else if t.deadline.Before(expires) {
		expires = t.deadline // never slide the attempt budget on heartbeat
	}
	until, err := store.RenewTx(ctx, tx, lease, expires)
	if err != nil {
		return err
	}
	if err = t.schedule(ctx, tx, &until, false); err != nil {
		return err
	}
	return tx.Commit()
}

// Queues keeps long streaming verification independent of short admission jobs.
func (c Client) Queues(db *sql.DB) []jobrunner.Queue {
	var out []jobrunner.Queue
	for _, queue := range []string{"file_open", "file_seal", "file_verify", "file_expire", "file_gc"} {
		q := jobrunner.Queue{Name: queue, Run: func(ctx context.Context) (bool, error) { return c.run(ctx, db, queue) }}
		if queue == "file_verify" {
			// The persisted session may predate a TTL or size-limit reduction.
			// Claim sets the actual, size-dependent attempt deadline.
			q.AttemptTimeout = maxUploadTTL
		}
		out = append(out, q)
	}
	if inventory, ok := c.Store.(filestore.Inventory); ok {
		out = append(out, c.reconciliation(db, inventory))
	}
	return out
}

// RunNext runs one available step, including expiry and garbage collection.
func (c Client) RunNext(ctx context.Context, db *sql.DB) (bool, error) { return c.run(ctx, db, "") }

func (c Client) run(ctx context.Context, db *sql.DB, queue string) (bool, error) {
	return c.runWithStore(ctx, db, queue, jobs.NewStore(db, jobs.Policy{MaxAttempts: 4}))
}

func (c Client) runWithStore(ctx context.Context, db *sql.DB, queue string, store *jobs.Store) (bool, error) {
	if c.Store == nil {
		return false, unavailable(nil)
	}
	var t task
	lease, err := t.claim(ctx, db, store, queue, c.Limits)
	if err != nil || lease == nil {
		return false, err
	}
	if t.queue == "file_expire" {
		return true, nil
	}
	if !t.deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, t.deadline)
		defer cancel()
	}
	attempt, stop := jobs.KeepAlive(ctx, 15*time.Second, func(heartbeat context.Context) error {
		return t.renew(heartbeat, db, store, lease)
	})
	opErr := t.perform(attempt, c.Store)
	stop()
	settle, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	tx, err := db.BeginTx(settle, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if t.queue == "file_gc" {
		if err = LockQuotaTx(settle, tx, t.tenant, t.project); err != nil {
			return false, err
		}
	}
	err = tx.QueryRowContext(settle, `SELECT charge='used' FROM file_uploads
 WHERE (tenant_id,project_id,id,state,revision)=($1,$2,$3,$4,$5) FOR UPDATE`,
		t.tenant, t.project, t.id, t.state, t.revision).Scan(&t.used)
	if errors.Is(err, sql.ErrNoRows) {
		return false, jobs.ErrLeaseLost
	}
	if err != nil {
		return false, err
	}

	mismatch := t.queue != "file_gc" && errors.Is(opErr, filestorebiz.ErrIntegrityMismatch)
	if opErr != nil && !mismatch {
		failure, err := store.FailTx(settle, tx, lease, "file_storage_failed")
		if err != nil {
			return false, err
		}
		if failure.Blocked && t.queue != "file_gc" {
			err = discardTx(settle, tx, t.tenant, t.project, t.id, "storage_failed", t.queue)
		} else {
			err = t.schedule(settle, tx, failure.NextAttemptAt, false)
		}
		if err != nil {
			return false, err
		}
		if err = tx.Commit(); err != nil {
			return false, err
		}
		return true, errors.New("file storage attempt failed")
	}

	if mismatch {
		err = discardTx(settle, tx, t.tenant, t.project, t.id, "integrity_mismatch", t.queue)
	} else {
		err = t.finish(settle, tx)
	}
	if err != nil {
		return false, err
	}
	if err = store.Complete(settle, tx, lease); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (t *task) perform(ctx context.Context, store filestore.Store) error {
	if t.queue == "file_verify" {
		// FailTx needs a live lease to count a slow read. Reserve four seconds
		// of the fixed margin, or half the remaining window if cut short.
		left := time.Until(t.deadline)
		if left <= 0 {
			return context.DeadlineExceeded
		}
		read, cancel := context.WithDeadline(ctx, t.deadline.Add(-min(4*time.Second, left/2)))
		defer cancel()
		digest, err := store.Verify(read, t.key, t.size, t.digest)
		if err != nil {
			return err
		}
		t.digest = digest
		return read.Err()
	}
	limit := 2 * time.Minute
	if t.queue == "file_open" {
		limit = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	switch t.queue {
	case "file_open":
		if finder, ok := store.(filestore.UploadFinder); ok {
			ids, err := finder.ListUploads(ctx, t.key)
			if err != nil {
				return err
			}
			if len(ids) > 0 {
				t.mpu = ids[0]
				// Only a fenced, persisted choice can distinguish a duplicate.
				// Leave other MPUs to reconciliation after that choice commits.
				return nil
			}
		}
		id, err := store.Create(ctx, t.key)
		t.mpu = id
		return err
	case "file_seal":
		var parts []filestorebiz.Part
		if err := json.Unmarshal(t.manifest, &parts); err != nil {
			return err
		}
		if err := store.Complete(ctx, t.key, t.mpu, parts); err != nil {
			// Complete may have succeeded before its response was lost. The key
			// is never reused and the next step still verifies all bytes.
			if ok, check := store.Exists(ctx, t.key); check == nil && ok {
				return nil
			}
			return err
		}
		return nil
	case "file_gc":
		if t.mpu != "" {
			if err := abortAll(ctx, store, t.key, []string{t.mpu}); err != nil {
				return err
			}
		}
		if finder, ok := store.(filestore.UploadFinder); ok {
			ids, err := finder.ListUploads(ctx, t.key)
			if err != nil {
				return err
			}
			if err = abortAll(ctx, store, t.key, ids); err != nil {
				return err
			}
			if len(ids) != 0 {
				remaining, err := finder.ListUploads(ctx, t.key)
				if err != nil {
					return err
				}
				if len(remaining) != 0 {
					return errors.New("multipart abort not yet visible")
				}
			}
		}
		if err := store.Delete(ctx, t.key); err != nil && !errors.Is(err, filestorebiz.ErrNotFound) {
			return err
		}
		exists, err := store.Exists(ctx, t.key)
		if err != nil {
			return err
		}
		if exists {
			return errors.New("object deletion not yet visible")
		}
		// An uncharged failed attempt can still have written temporary objects.
		if t.used {
			return (Client{Store: store}).DeleteDerived(ctx, DerivedPrefix(t.tenant, t.project, t.id))
		}
	}
	return nil
}

func abortAll(ctx context.Context, store filestore.Store, key string, ids []string) error {
	for _, id := range ids {
		if err := store.Abort(ctx, key, id); err != nil && !errors.Is(err, filestorebiz.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (t *task) finish(ctx context.Context, tx *sql.Tx) error {
	if t.queue == "file_gc" {
		_, err := tx.ExecContext(ctx, `WITH refund AS (
 UPDATE file_uploads SET state='discarded',charge='released',released_at=clock_timestamp(),revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND state='discarding'
 RETURNING size_bytes,cleanup_derived_bytes)
 UPDATE file_quotas q SET reserved_bytes=q.reserved_bytes-CASE WHEN $4 THEN 0 ELSE r.size_bytes END,
 derived_bytes=q.derived_bytes-r.cleanup_derived_bytes,
 used_bytes=q.used_bytes-CASE WHEN $4 THEN r.size_bytes ELSE 0 END
 FROM refund r WHERE q.tenant_id=$1 AND q.project_id=$2`, t.tenant, t.project, t.id, t.used)
		return err
	}
	next := map[string]string{"file_open": "uploading", "file_seal": "verifying", "file_verify": "verified"}[t.queue]
	_, err := tx.ExecContext(ctx, `UPDATE file_uploads SET state=$4,mpu_id=NULLIF($5,''),job_ready_at=clock_timestamp(),delete_after=NULL,
 stage_due_at=CASE WHEN $4='verifying' THEN clock_timestamp() ELSE stage_due_at END,
 verified_at=CASE WHEN $4='verified' THEN clock_timestamp() ELSE verified_at END,
 sha256=COALESCE(sha256,decode(NULLIF($6,''),'hex')),revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, t.tenant, t.project, t.id, next, t.mpu, t.digest)
	return err
}
