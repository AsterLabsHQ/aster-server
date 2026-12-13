package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

const (
	automationEventJobs      = "automation_event"
	automationDeadlineJobs   = "automation_deadline"
	automationRecurringJobs  = "automation_recurring_deadline"
	automationDwellJobs      = "automation_dwell"
	automationCollectionJobs = "automation_collection"
	automationDigestJobs     = "automation_metric_digest"
)

// Global discovery excludes unclaimable work before LIMIT. A claimed key
// uses the second branch to re-read exactly its candidate under domain locks.
const automationJobAvailableSQL = `NOT EXISTS (
	SELECT 1 FROM background_job_leases pending
	WHERE (pending.queue_kind,pending.tenant_id,pending.scope_id,pending.job_key) =
		(job.queue_kind,p.tenant_id,p.id,job.id)
	AND (pending.blocked_at IS NOT NULL OR pending.available_at > statement_timestamp()
		OR pending.leased_until > statement_timestamp())
)`

const scheduledAutomationJobSelectedSQL = `(($3::text = '' AND ` + automationJobAvailableSQL + `)
	OR job.id = $3)`

const selectScheduledAutomationJobStart = `SELECT p.tenant_id, p.id, due.job_id FROM projects p JOIN LATERAL (`

const selectScheduledAutomationJobEnd = `) due ON true
	WHERE p.deleted_at IS NULL AND project_scope_is_active(p.tenant_id,p.id)
	ORDER BY due.scheduled_for,p.tenant_id,p.id LIMIT 1 FOR UPDATE OF p SKIP LOCKED`

type automationLeaseStep func(context.Context, *jobs.Lease) (bool, error)

type automationDeadLetter func(context.Context, *sql.Tx, jobs.Key) error

type scheduledAutomationStep func(context.Context, *sql.Tx, jobs.Key, int64) (bool, error)

type scheduledAutomationCandidate interface {
	ruleIdentifier() string
}

func runScheduledCandidate[C scheduledAutomationCandidate](
	s *Service, ctx context.Context, key jobs.Key, selectionErr error, now time.Time,
	load func(context.Context, *sql.Tx, jobs.Key, time.Time) (C, error),
	process func(context.Context, *sql.Tx, automationRuleRevision, int64, C) (bool, error),
	consume func(context.Context, *sql.Tx, automationRuleRevision, C) error,
) (bool, error) {
	return s.runScheduledAutomation(ctx, key, selectionErr,
		func(ctx context.Context, tx *sql.Tx, key jobs.Key, configRevision int64) (bool, error) {
			candidate, err := load(ctx, tx, key, now)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			rule, err := loadAutomationRule(ctx, tx, key.TenantID, key.ScopeID, candidate.ruleIdentifier())
			if err != nil {
				return false, err
			}
			return process(ctx, tx, rule, configRevision, candidate)
		},
		func(ctx context.Context, tx *sql.Tx, key jobs.Key) error {
			candidate, err := load(ctx, tx, key, now)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			rule, err := loadAutomationRule(ctx, tx, key.TenantID, key.ScopeID, candidate.ruleIdentifier())
			if err != nil {
				return err
			}
			return consume(ctx, tx, rule, candidate)
		})
}

func scanAutomationJob(ctx context.Context, row scanner, queue string) (jobs.Key, error) {
	key := jobs.Key{Queue: queue}
	err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		telemetry.RecordWorkerRunnable(ctx, queue, err == nil)
	}
	return key, err
}

func (s *Service) runScheduledAutomation(ctx context.Context, key jobs.Key, selectionErr error, step scheduledAutomationStep, terminal automationDeadLetter) (bool, error) {
	if errors.Is(selectionErr, sql.ErrNoRows) {
		return false, nil
	}
	if selectionErr != nil {
		return false, selectionErr
	}
	return s.runAutomationLease(ctx, key, func(ctx context.Context, lease *jobs.Lease) (bool, error) {
		transaction, err := platformdb.BeginManaged(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			return false, err
		}
		defer transaction.Rollback()
		tx := transaction.Tx
		var configRevision int64
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision,0) FROM projects p
			WHERE (p.tenant_id,p.id)=($1,$2) AND p.deleted_at IS NULL
			FOR UPDATE OF p SKIP LOCKED`, key.TenantID, key.ScopeID).Scan(&configRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		active, err := s.collaborators.Worker.LockedProjectScopeActive(ctx, tx, key.TenantID, key.ScopeID)
		if err != nil || !active {
			return false, err
		}
		advanced, err := step(ctx, tx, key, configRevision)
		if err != nil || !advanced {
			return false, err
		}
		if err := s.workerJobs.Complete(ctx, tx, lease); err != nil {
			return false, err
		}
		return true, transaction.Commit()
	}, terminal)
}

func (s *Service) runAutomationLease(ctx context.Context, key jobs.Key, step automationLeaseStep, terminal automationDeadLetter) (bool, error) {
	lease, err := s.workerJobs.Claim(ctx, key)
	if err != nil || lease == nil {
		return false, err
	}
	execution, stop := s.workerJobs.KeepAlive(ctx, lease)
	defer stop()
	if s.workerJobs.RequiresFinalization(lease) {
		return s.finalizeAutomationJob(ctx, key, lease, "", terminal)
	}
	advanced, err := step(execution, lease)
	if advanced && err == nil {
		return true, nil
	}
	if errors.Is(err, jobs.ErrLeaseLost) || errors.Is(context.Cause(execution), jobs.ErrLeaseLost) {
		return false, nil
	}
	if err == nil || errors.Is(err, errAutomationProjectBusy) || automationDomainCode(err) != "" {
		releaseErr := s.workerJobs.Release(ctx, lease)
		if releaseErr != nil && !errors.Is(releaseErr, jobs.ErrLeaseLost) {
			if errors.Is(err, errAutomationProjectBusy) {
				return false, releaseErr
			}
			return false, errors.Join(err, releaseErr)
		}
		return false, err
	}
	reason := "automation_worker_failed"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(execution.Err(), context.DeadlineExceeded) {
		reason = "automation_worker_timeout"
	} else if errors.Is(ctx.Err(), context.Canceled) {
		reason = "automation_worker_canceled"
	}
	var blocked bool
	var settlementErr error
	if s.workerJobs.IsFinalAttempt(lease) {
		blocked, settlementErr = s.finalizeAutomationJob(ctx, key, lease, reason, terminal)
	} else {
		// Transient failures never wait on another automation queue's project lock.
		_, settlementErr = s.workerJobs.Fail(ctx, lease, reason)
	}
	if errors.Is(settlementErr, jobs.ErrLeaseLost) {
		settlementErr = nil
	}
	return blocked, errors.Join(err, settlementErr)
}

func (s *Service) finalizeAutomationJob(ctx context.Context, key jobs.Key, lease *jobs.Lease, reason string, terminal automationDeadLetter) (bool, error) {
	settlement, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	blocked, err := s.settleAutomationFailure(settlement, key, lease, reason, terminal)
	if err == nil {
		return blocked, nil
	}
	if errors.Is(err, jobs.ErrLeaseLost) {
		return false, nil
	}
	// Preserve the last failure before retrying only the terminal transition.
	// The cap and delay are durable even while a foreground project lock remains held.
	deferErr := s.workerJobs.DeferFinalization(ctx, lease, reason)
	if errors.Is(deferErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	if state, _ := platformdb.SQLState(err); state == "55P03" && deferErr == nil {
		return false, nil
	}
	return false, errors.Join(err, deferErr)
}

func (s *Service) settleAutomationFailure(ctx context.Context, key jobs.Key, lease *jobs.Lease, reason string, terminal automationDeadLetter) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// An exclusive project lock covers the shared event path as well as every
	// scheduled path. No domain change can overtake terminal advancement.
	var projectID string
	lockErr := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE NOWAIT`,
		key.TenantID, key.ScopeID).Scan(&projectID)
	if lockErr != nil && !errors.Is(lockErr, sql.ErrNoRows) {
		return false, lockErr
	}
	blocked := s.workerJobs.RequiresFinalization(lease)
	if blocked {
		if err := s.workerJobs.FinalizeTx(ctx, tx, lease); err != nil {
			return false, err
		}
	} else {
		failure, err := s.workerJobs.FailTx(ctx, tx, lease, reason)
		if err != nil {
			return false, err
		}
		blocked = failure.Blocked
	}
	if blocked && lockErr == nil {
		if err := terminal(ctx, tx, key); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return blocked, nil
}
