package files

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/platform/jobs"
)

type task struct {
	tenant, project, id, state, queue, key, mpu, digest string
	size, revision                                      int64
	used                                                bool
	manifest                                            []byte
}

const candidateSQL = `WITH candidates AS (
 SELECT tenant_id,project_id,id,state,object_key,mpu_id,size_bytes,sha256,revision,sealed_parts,created_at,
 CASE WHEN state='discarding' THEN 'file_gc'
      WHEN expires_at<=statement_timestamp() THEN 'file_expire'
      WHEN state='opening' THEN 'file_open'
      WHEN state='sealing' THEN 'file_seal'
      WHEN state='verifying' THEN 'file_verify' END AS queue
 FROM file_uploads
 WHERE state NOT IN ('committed','discarded')
 AND (state<>'discarding' OR delete_after<=statement_timestamp())
)
SELECT tenant_id,project_id,id,state,queue,object_key,COALESCE(mpu_id,''),size_bytes,encode(sha256,'hex'),revision,sealed_parts
FROM candidates u WHERE queue IS NOT NULL AND ($1='' OR queue=$1)
 AND NOT EXISTS (SELECT FROM background_job_leases l WHERE
 l.tenant_id=u.tenant_id AND l.scope_id=u.project_id AND l.job_key=u.id::text
 AND l.queue_kind IN ('file_open','file_seal','file_verify','file_gc','file_expire')
 AND (l.leased_until>statement_timestamp() OR
 (l.queue_kind=u.queue AND (l.blocked_at IS NOT NULL OR l.available_at>statement_timestamp()))))
ORDER BY created_at,id LIMIT 1`

// Queues keeps long streaming verification independent of short admission jobs.
func (c Client) Queues(db *sql.DB) []jobs.Queue {
	var out []jobs.Queue
	for _, queue := range []string{"file_open", "file_seal", "file_verify", "file_expire", "file_gc"} {
		out = append(out, jobs.Queue{Name: queue, Run: func(ctx context.Context) (bool, error) { return c.run(ctx, db, queue) }})
	}
	if inventory, ok := c.Store.(filestore.Inventory); ok {
		out = append(out, c.reconciliation(db, inventory))
	}
	return out
}

// RunNext runs one available step, including expiry and garbage collection.
func (c Client) RunNext(ctx context.Context, db *sql.DB) (bool, error) { return c.run(ctx, db, "") }

func (c Client) run(ctx context.Context, db *sql.DB, queue string) (bool, error) {
	if c.Store == nil {
		return false, unavailable(nil)
	}
	var t task
	err := db.QueryRowContext(ctx, candidateSQL, queue).Scan(&t.tenant, &t.project, &t.id, &t.state, &t.queue, &t.key, &t.mpu, &t.size, &t.digest, &t.revision, &t.manifest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(db, jobs.Policy{MaxAttempts: 4})
	lease, err := store.Claim(ctx, jobs.Key{Queue: t.queue, TenantID: t.tenant, ScopeID: t.project, ID: t.id})
	if err != nil || lease == nil {
		return false, err
	}
	attempt, stop := store.KeepAlive(ctx, lease)
	defer stop()
	// A poller may have read a stale candidate before another worker committed.
	var current bool
	err = db.QueryRowContext(attempt, `SELECT EXISTS(SELECT FROM file_uploads WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND revision=$4 AND state=$5)`,
		t.tenant, t.project, t.id, t.revision, t.state).Scan(&current)
	if err != nil {
		return false, err
	}
	if !current {
		return false, store.Release(ctx, lease)
	}
	opErr := t.perform(attempt, c.Store)
	settle, cancel := jobs.SettlementContext(ctx)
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
	var revision int64
	var expired bool
	if err = tx.QueryRowContext(settle, `SELECT revision, expires_at<=clock_timestamp(),charge='used' FROM file_uploads
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 FOR UPDATE`, t.tenant, t.project, t.id).Scan(&revision, &expired, &t.used); err != nil {
		return false, err
	}
	complete := true
	if revision == t.revision {
		reason := ""
		switch {
		case expired && t.queue != "file_gc":
			reason = "expired"
		case t.queue != "file_gc" && errors.Is(opErr, filestore.ErrIntegrityMismatch):
			reason = "integrity_mismatch"
		case opErr != nil:
			failure, e := store.FailTx(settle, tx, lease, "file_storage_failed")
			if e != nil {
				return false, e
			}
			complete = false
			if failure.Blocked && t.queue != "file_gc" {
				reason = "storage_failed"
			}
		}
		if reason != "" {
			_, err = tx.ExecContext(settle, `UPDATE file_uploads SET state='discarding',failure_code=$4,delete_after=clock_timestamp(),revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, t.tenant, t.project, t.id, reason)
		} else if opErr == nil {
			err = t.finish(settle, tx)
		}
		if err != nil {
			return false, err
		}
	}
	if complete {
		if err = store.Complete(settle, tx, lease); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	if opErr != nil && !complete {
		return true, errors.New("file storage attempt failed")
	}
	return true, nil
}

func (t *task) perform(ctx context.Context, store filestore.Store) error {
	limit := 2 * time.Minute
	if t.queue == "file_open" {
		limit = time.Minute
	}
	if t.queue == "file_verify" {
		limit = 10 * time.Minute
		if deadline, ok := ctx.Deadline(); ok {
			limit = max(limit, time.Until(deadline))
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	switch t.queue {
	case "file_expire":
		return nil
	case "file_open":
		if finder, ok := store.(filestore.UploadFinder); ok {
			ids, err := finder.ListUploads(ctx, t.key)
			if err != nil {
				return err
			}
			if len(ids) > 0 {
				t.mpu = ids[0]
				return abortAll(ctx, store, t.key, ids[1:])
			}
		}
		id, err := store.Create(ctx, t.key)
		t.mpu = id
		return err
	case "file_seal":
		var parts []filestore.Part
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
	case "file_verify":
		return store.Verify(ctx, t.key, t.size, t.digest)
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
		if err := store.Delete(ctx, t.key); err != nil && !errors.Is(err, filestore.ErrNotFound) {
			return err
		}
		exists, err := store.Exists(ctx, t.key)
		if err != nil {
			return err
		}
		if exists {
			return errors.New("object deletion not yet visible")
		}
	}
	return nil
}

func abortAll(ctx context.Context, store filestore.Store, key string, ids []string) error {
	for _, id := range ids {
		if err := store.Abort(ctx, key, id); err != nil && !errors.Is(err, filestore.ErrNotFound) {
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
 RETURNING size_bytes)
 UPDATE file_quotas q SET reserved_bytes=q.reserved_bytes-CASE WHEN $4 THEN 0 ELSE r.size_bytes END,
 used_bytes=q.used_bytes-CASE WHEN $4 THEN r.size_bytes ELSE 0 END
 FROM refund r WHERE q.tenant_id=$1 AND q.project_id=$2`, t.tenant, t.project, t.id, t.used)
		return err
	}
	next := map[string]string{"file_open": "uploading", "file_seal": "verifying", "file_verify": "verified"}[t.queue]
	_, err := tx.ExecContext(ctx, `UPDATE file_uploads SET state=$4,mpu_id=NULLIF($5,''),
 verified_at=CASE WHEN $4='verified' THEN clock_timestamp() ELSE verified_at END,revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, t.tenant, t.project, t.id, next, t.mpu)
	return err
}
