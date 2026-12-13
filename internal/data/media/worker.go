package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const Recipe = "preview-v1"

type File struct{ Tenant, Project, ID string }
type Worker struct {
	DB        *sql.DB
	Files     files.Client
	Node      *Launcher
	Timeout   time.Duration
	heartbeat time.Duration
}

type task struct {
	File
	run, recipe, attempt, key, sha string
	size                           int64
	generation                     int
	deadline                       time.Time
	lease                          *jobs.Lease
}

func (t *task) prefix() string {
	return files.DerivedPrefix(t.Tenant, t.Project, t.ID) + t.recipe + "/" + strconv.Itoa(t.generation) + "/" + t.attempt + "/"
}

func (t *task) job() jobs.Key {
	return jobs.Key{Queue: "media_process", TenantID: t.Tenant, ScopeID: t.Project, ID: t.run}
}

// EnqueueTx belongs in the transaction creating the direct business reference.
// A retry of that transaction never replaces an existing or reviewed run.
func EnqueueTx(ctx context.Context, tx *sql.Tx, f File, recipe string, generation int) (string, error) {
	if recipe != Recipe || generation < 1 {
		return "", errors.New("invalid media recipe or generation")
	}
	if _, _, _, err := files.SourceTx(ctx, tx, f.Tenant, f.Project, f.ID); err != nil {
		return "", err
	}
	var id string
	err := tx.QueryRowContext(ctx, `INSERT INTO media_runs(tenant_id,project_id,file_id,id,recipe,generation)
 VALUES ($1,$2,$3,$4,$5,$6)
 ON CONFLICT (tenant_id,project_id,file_id,recipe,generation) DO UPDATE SET recipe=excluded.recipe RETURNING id`,
		f.Tenant, f.Project, f.ID, uuid.NewString(), recipe, generation).Scan(&id)
	return id, err
}

// RetireTx runs before files.RetireTx under the same quota and file locks.
// Published bytes remain charged until file GC confirms physical deletion.
func RetireTx(ctx context.Context, tx *sql.Tx, f File) error {
	if err := files.LockQuotaTx(ctx, tx, f.Tenant, f.Project); err != nil {
		return err
	}
	if _, _, _, err := files.SourceTx(ctx, tx, f.Tenant, f.Project, f.ID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM media_runs WHERE tenant_id=$1 AND project_id=$2 AND file_id=$3 RETURNING id`, f.Tenant, f.Project, f.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := jobs.SettleTx(ctx, tx, (&task{File: f, run: id}).job()); err != nil {
			return err
		}
	}
	return nil
}

func (w Worker) Queues() []jobrunner.Queue {
	return []jobrunner.Queue{{Name: "media_process", Run: w.RunNext}, jobrunner.Periodic("media_cleanup", time.Minute, func(ctx context.Context) (int64, error) {
		return w.sweep(ctx)
	})}
}

func (w Worker) sweep(ctx context.Context) (int64, error) {
	var count int64
	for count < 50 {
		var id, prefix string
		err := w.DB.QueryRowContext(ctx, `UPDATE media_staging SET cleanup_after=clock_timestamp()+interval '5 minutes'
 WHERE attempt_id=(SELECT attempt_id FROM media_staging WHERE cleanup_after<clock_timestamp()
 ORDER BY cleanup_after LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING attempt_id,prefix`).Scan(&id, &prefix)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return count, err
		}
		if err = w.Files.DeleteDerived(ctx, prefix); err != nil {
			return count, err
		}
		if _, err = w.DB.ExecContext(ctx, `DELETE FROM media_staging WHERE attempt_id=$1`, id); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func (w Worker) claim(ctx context.Context, store *jobs.Store) (*task, error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t := &task{attempt: strings.ReplaceAll(uuid.NewString(), "-", "")}
	err = tx.QueryRowContext(ctx, `SELECT tenant_id,project_id,file_id,id,recipe,generation FROM media_runs
 WHERE state='queued' AND job_ready_at<=statement_timestamp() ORDER BY job_ready_at,created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`).
		Scan(&t.Tenant, &t.Project, &t.ID, &t.run, &t.recipe, &t.generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.deadline, _ = ctx.Deadline()
	t.lease, err = store.ClaimTx(ctx, tx, t.job(), t.deadline)
	if err != nil || t.lease == nil {
		return nil, err
	}
	if err = t.schedule(ctx, tx, t.lease.LeasedUntil); err != nil {
		return nil, err
	}
	// An attempt can only publish before its immutable deadline. Wait out late PUTs.
	_, err = tx.ExecContext(ctx, `INSERT INTO media_staging(attempt_id,prefix,cleanup_after) VALUES($1,$2,$3)`, t.attempt, t.prefix(), t.deadline.Add(10*time.Minute))
	if err != nil {
		return nil, err
	}
	return t, tx.Commit()
}

func (t *task) schedule(ctx context.Context, tx *sql.Tx, when time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE media_runs SET job_ready_at=$4,attempt_id=$5
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, t.Tenant, t.Project, t.run, when, t.attempt)
	return err
}

func (t *task) lock(ctx context.Context, tx *sql.Tx) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM media_runs WHERE tenant_id=$1 AND project_id=$2 AND id=$3
 AND file_id=$4 AND recipe=$5 AND generation=$6 AND attempt_id=$7 AND state='queued' FOR UPDATE`,
		t.Tenant, t.Project, t.run, t.ID, t.recipe, t.generation, t.attempt).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return jobs.ErrLeaseLost
	}
	return err
}

func (w Worker) renew(ctx context.Context, store *jobs.Store, t *task) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = t.lock(ctx, tx); err != nil {
		return err
	}
	until, err := store.RenewTx(ctx, tx, t.lease, t.deadline)
	if err != nil {
		return err
	}
	if err = t.schedule(ctx, tx, until); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	_, err = w.Node.control(ctx, t, "PUT", nil, until)
	return err
}

func (w Worker) RunNext(parent context.Context) (bool, error) {
	if w.Node == nil {
		return false, errNode
	}
	if w.Timeout == 0 {
		w.Timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parent, w.Timeout)
	defer cancel()
	store := jobs.NewStore(w.DB, jobs.Policy{MaxAttempts: 4})
	t, err := w.claim(ctx, store)
	if err != nil || t == nil {
		return false, err
	}
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return true, err
	}
	defer tx.Rollback()
	t.key, t.size, t.sha, err = files.SourceTx(ctx, tx, t.Tenant, t.Project, t.ID)
	if err != nil {
		return true, err
	}
	if err = tx.Commit(); err != nil {
		return true, err
	}
	if w.heartbeat == 0 {
		w.heartbeat = 15 * time.Second
	}
	// Reserve time to record a timeout before the final lease fence expires.
	ioCtx, stopIO := context.WithDeadline(ctx, t.deadline.Add(-min(4*time.Second, w.Timeout/4)))
	defer stopIO()
	live, stop := jobs.KeepAlive(ioCtx, w.heartbeat, func(c context.Context) error { return w.renew(c, store, t) })
	defer stop()
	defer w.Node.cancel(parent, t)
	m, opErr := w.process(live, t)
	if cause := context.Cause(live); cause != nil {
		opErr = cause
	}
	stop()
	settle, end := jobrunner.SettlementContext(parent)
	defer end()
	return true, w.finish(settle, store, t, m, opErr)
}

func (w Worker) process(ctx context.Context, t *task) (*manifest, error) {
	if t.recipe != Recipe {
		return nil, errInvalid
	}
	src, err := w.Files.OpenSource(ctx, t.key)
	if err != nil {
		return nil, err
	}
	state, err := w.Node.control(ctx, t, "PUT", src, t.lease.LeasedUntil)
	if err != nil {
		return nil, err
	}
	names, err := w.Node.wait(ctx, t, state)
	if err != nil {
		return nil, err
	}
	return w.accept(ctx, t, names)
}

func (w Worker) finish(ctx context.Context, store *jobs.Store, t *task, m *manifest, opErr error) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = files.LockQuotaTx(ctx, tx, t.Tenant, t.Project); err != nil {
		return err
	}
	if _, _, _, err = files.SourceTx(ctx, tx, t.Tenant, t.Project, t.ID); err != nil {
		return err
	}
	if err = t.lock(ctx, tx); err != nil {
		return err
	}
	state, code := "failed", "processing_failed"
	var data []byte
	var size int64
	terminal := true
	switch {
	case errors.Is(opErr, errLimit):
		state, code = "unsupported", "media_limit"
	case errors.Is(opErr, errInvalid):
		code = "invalid_output"
	case opErr != nil:
		if errors.Is(opErr, jobs.ErrLeaseLost) {
			return jobs.ErrLeaseLost
		}
		if errors.Is(opErr, errBusy) {
			if err = t.schedule(ctx, tx, time.Now().Add(3*time.Second)); err != nil {
				return err
			}
			if err = store.Fence(ctx, tx, t.lease); err != nil {
				return err
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			// Busy nodes are a wait, not an attempt. Retain earlier failures.
			return store.Release(ctx, t.lease)
		} else {
			f, fail := store.FailTx(ctx, tx, t.lease, code)
			if fail != nil {
				return fail
			}
			terminal = false
			if !f.Blocked {
				if err = t.schedule(ctx, tx, *f.NextAttemptAt); err != nil {
					return err
				}
				return tx.Commit()
			}
		}
	case m.FailureCode != "":
		code = m.FailureCode
		if code == "unsupported" || code == "media_limit" {
			state = "unsupported"
		}
	default:
		size = m.total()
		if err = files.ChargeDerivedTx(ctx, tx, t.Tenant, t.Project, t.ID, size, w.Files.Limits.Defaults().DerivedBytes); errors.Is(err, files.ErrDerivedQuota) {
			size, code = 0, "derived_quota"
		} else if err != nil {
			return err
		} else {
			state, code = "ready", ""
			data, err = json.Marshal(m)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM media_staging WHERE attempt_id=$1`, t.attempt); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE media_runs SET state=$4,failure_code=NULLIF($5,''),manifest=$6,output_bytes=$7,finished_at=clock_timestamp()
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, t.Tenant, t.Project, t.run, state, code, data, size)
	if err != nil {
		return err
	}
	// Last statement. A stolen or expired token rolls back the manifest AND quota.
	if terminal {
		if err = store.Complete(ctx, tx, t.lease); err != nil {
			return err
		}
	}
	return tx.Commit()
}
