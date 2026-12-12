// Package jobs provides leases and bounded execution for database-backed workers.
package jobs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const settlementTimeout = 4 * time.Second

// SettlementContext allows a short outcome write after the business transaction
// and any canceled transport attempt have returned.
func SettlementContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settlementTimeout)
}

var ErrLeaseLost = errors.New("background job lease expired or was reclaimed")

// Key identifies one generation of domain work. The business domain still
// owns the payload, lifecycle checks, and eventual result.
type Key struct {
	Queue    string
	TenantID string
	ScopeID  string
	ID       string
}

type Policy struct {
	LeaseDuration     time.Duration
	HeartbeatInterval time.Duration
	RetryBase         time.Duration
	RetryLimit        time.Duration
	MaxAttempts       int
}

func (p Policy) defaults() Policy {
	if p.LeaseDuration <= 0 {
		p.LeaseDuration = 45 * time.Second
	}
	if p.HeartbeatInterval <= 0 || p.HeartbeatInterval >= p.LeaseDuration {
		p.HeartbeatInterval = max(time.Nanosecond, p.LeaseDuration/3)
	}
	if p.RetryBase <= 0 {
		p.RetryBase = 30 * time.Second
	}
	if p.RetryLimit < p.RetryBase {
		p.RetryLimit = max(p.RetryBase, 30*time.Minute)
	}
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = 10
	}
	return p
}

func RetryDelay(priorFailures int) time.Duration {
	return (Policy{}).defaults().delay(priorFailures)
}

func (p Policy) delay(priorFailures int) time.Duration {
	delay := p.RetryBase
	for i := 0; i < priorFailures && delay < p.RetryLimit; i++ {
		if delay > p.RetryLimit/2 {
			return p.RetryLimit
		}
		delay *= 2
	}
	return delay
}

type Store struct {
	db     *sql.DB
	policy Policy
}

func NewStore(db *sql.DB, policy Policy) *Store {
	return &Store{db: db, policy: policy.defaults()}
}

type Lease struct {
	Key         Key
	Token       string
	Attempts    int
	LeasedUntil time.Time // Database expiry at claim time. Fence checks live ownership.
}

type Failure struct {
	Attempt       int
	NextAttemptAt *time.Time
	Blocked       bool
}

// IsFinalAttempt reports whether this lease's next recorded failure is terminal.
func (s *Store) IsFinalAttempt(lease *Lease) bool {
	return lease.Attempts+1 >= s.policy.MaxAttempts
}

// RequiresFinalization reports that the last execution failure was recorded and
// that a claimed job can only finish its domain dead-letter transition.
func (s *Store) RequiresFinalization(lease *Lease) bool {
	return lease.Attempts >= s.policy.MaxAttempts
}

// DeferFinalization records the attempt limit independently of the domain lock.
// Subsequent owners may finish the dead-letter transition without replaying work.
func (s *Store) DeferFinalization(ctx context.Context, lease *Lease, reason string) error {
	settlement, cancel := SettlementContext(ctx)
	defer cancel()
	if strings.TrimSpace(reason) == "" {
		reason = "worker_error"
	}
	result, err := s.db.ExecContext(settlement, lockedLease+`UPDATE background_job_leases
		SET attempts=$6, available_at=clock_timestamp()+$7::bigint * interval '1 microsecond',
			failure_code=CASE WHEN attempts>=$6 THEN failure_code ELSE $8 END,
			lease_token=NULL, leased_until=NULL
		FROM locked WHERE `+leaseMatch+` AND locked.previous_until>clock_timestamp() AND attempts >= $6 - 1`,
		append(leaseArgs(lease), s.policy.MaxAttempts, s.policy.RetryBase.Microseconds(), reason)...)
	return leaseAffected(result, err)
}

// FinalizeTx records the dead letter in the same transaction as the domain
// outcome of an exhausted job.
func (s *Store) FinalizeTx(ctx context.Context, tx *sql.Tx, lease *Lease) error {
	result, err := tx.ExecContext(ctx, lockedLease+`UPDATE background_job_leases
		SET blocked_at=clock_timestamp(), lease_token=NULL, leased_until=NULL
		FROM locked WHERE `+leaseMatch+` AND locked.previous_until>clock_timestamp() AND attempts >= $6`,
		append(leaseArgs(lease), s.policy.MaxAttempts)...)
	return leaseAffected(result, err)
}

type leaseQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) Claim(ctx context.Context, key Key) (*Lease, error) {
	return s.claim(ctx, s.db, key, time.Time{})
}

// ClaimTx acquires a lease in the caller's domain transaction. A zero deadline
// uses the policy duration alone. An elapsed deadline or busy key returns nil.
func (s *Store) ClaimTx(ctx context.Context, tx *sql.Tx, key Key, deadline time.Time) (*Lease, error) {
	return s.claim(ctx, tx, key, deadline)
}

func (s *Store) claim(ctx context.Context, q leaseQueryer, key Key, deadline time.Time) (*Lease, error) {
	if key.Queue == "" || key.TenantID == "" || key.ID == "" {
		return nil, errors.New("background job claim requires queue, tenant and job key")
	}
	claim, cancel := AdmissionContext(ctx)
	defer cancel()
	if err := claim.Err(); err != nil {
		return nil, err
	}
	lease := Lease{Key: key, Token: uuid.NewString()}
	err := q.QueryRowContext(claim, `INSERT INTO background_job_leases AS current
		(queue_kind,tenant_id,scope_id,job_key,lease_token,leased_until)
		SELECT $1,$2,$3,$4,$5,LEAST(clock_timestamp() + $6::bigint * interval '1 microsecond',$7::timestamptz)
		WHERE $7::timestamptz IS NULL OR $7 > clock_timestamp()
		ON CONFLICT (queue_kind,tenant_id,scope_id,job_key) DO UPDATE
		SET lease_token=EXCLUDED.lease_token,
			leased_until=LEAST(clock_timestamp() + $6::bigint * interval '1 microsecond',$7::timestamptz)
		WHERE current.blocked_at IS NULL AND current.available_at <= clock_timestamp()
		AND (current.lease_token IS NULL OR current.leased_until <= clock_timestamp())
		AND ($7::timestamptz IS NULL OR $7 > clock_timestamp())
		RETURNING attempts,leased_until`, s.timedLeaseArgs(&lease, deadline)...).Scan(&lease.Attempts, &lease.LeasedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &lease, nil
}

const leaseMatch = `(queue_kind,tenant_id,scope_id,job_key,lease_token)=($1,$2,$3,$4,$5)`

// Test expiry outside the locking SELECT. A predicate inside it could pass
// before waiting on another transaction and admit an already expired owner.
const lockedLease = `WITH locked AS MATERIALIZED (
	SELECT leased_until AS previous_until,attempts AS prior_attempts
	FROM background_job_leases WHERE ` + leaseMatch + ` FOR UPDATE
) `

func leaseArgs(l *Lease) []any {
	return []any{l.Key.Queue, l.Key.TenantID, l.Key.ScopeID, l.Key.ID, l.Token}
}

func (s *Store) timedLeaseArgs(lease *Lease, deadline time.Time) []any {
	return append(leaseArgs(lease), s.policy.LeaseDuration.Microseconds(), sql.NullTime{Time: deadline, Valid: !deadline.IsZero()})
}

func leaseAffected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err == nil && rows != 1 {
		return ErrLeaseLost
	}
	return err
}

// KeepAlive renews the independent metadata row. If renewal fails or ownership
// changes, cancel the attempt; the transaction-tail fence also rejects old owners.
func (s *Store) KeepAlive(ctx context.Context, lease *Lease) (context.Context, func()) {
	return KeepAlive(ctx, s.policy.HeartbeatInterval, func(heartbeat context.Context) error {
		_, err := s.renew(heartbeat, s.db, lease, time.Time{})
		return err
	})
}

// RenewTx returns the database expiry for the current live owner. Pass the
// effective business deadline on every heartbeat, or zero for uncapped work.
func (s *Store) RenewTx(ctx context.Context, tx *sql.Tx, lease *Lease, deadline time.Time) (time.Time, error) {
	return s.renew(ctx, tx, lease, deadline)
}

func (s *Store) renew(ctx context.Context, q leaseQueryer, lease *Lease, deadline time.Time) (time.Time, error) {
	if lease == nil || lease.Token == "" {
		return time.Time{}, ErrLeaseLost
	}
	var until time.Time
	err := q.QueryRowContext(ctx, lockedLease+`UPDATE background_job_leases
	SET leased_until=LEAST(clock_timestamp() + $6::bigint * interval '1 microsecond',$7::timestamptz)
	FROM locked WHERE `+leaseMatch+` AND locked.previous_until > clock_timestamp()
		AND ($7::timestamptz IS NULL OR $7 > clock_timestamp())
	RETURNING leased_until`, s.timedLeaseArgs(lease, deadline)...).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrLeaseLost
	}
	return until, err
}

// KeepAlive links a domain-owned lease renewal to the lifetime of an attempt.
func KeepAlive(ctx context.Context, interval time.Duration, renew func(context.Context) error) (context.Context, func()) {
	attempt, stop := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		poll := time.NewTicker(interval)
		defer poll.Stop()
		for {
			select {
			case <-attempt.Done():
				return
			case <-poll.C:
				heartbeat, cancel := context.WithTimeout(attempt, interval)
				err := renew(heartbeat)
				cancel()
				if err != nil {
					stop(err)
					return
				}
			}
		}
	}()
	return attempt, func() { stop(nil); <-done }
}

// Fence locks the metadata under the domain's transaction before it applies a
// critical final change. Complete normally suffices for this at commit time.
func (s *Store) Fence(ctx context.Context, tx *sql.Tx, lease *Lease) error {
	_, err := lockLiveLease(ctx, tx, lease)
	return err
}

func lockLiveLease(ctx context.Context, tx *sql.Tx, lease *Lease) (int, error) {
	var prior int
	err := tx.QueryRowContext(ctx, lockedLease+`SELECT prior_attempts FROM locked
		WHERE previous_until > clock_timestamp()`, leaseArgs(lease)...).Scan(&prior)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrLeaseLost
	}
	return prior, err
}

// Complete removes the current valid lease in the same transaction as the
// domain result. A rollback retains the claim for recovery.
func (s *Store) Complete(ctx context.Context, tx *sql.Tx, lease *Lease) error {
	result, err := tx.ExecContext(ctx, lockedLease+`DELETE FROM background_job_leases USING locked
		WHERE `+leaseMatch+` AND locked.previous_until > clock_timestamp()`, leaseArgs(lease)...)
	return leaseAffected(result, err)
}

// RetireTx revokes one exact owner, including an expired owner. The caller
// must lock and verify the corresponding domain attempt before revocation.
// A worker committing its own result must use Complete instead.
func (s *Store) RetireTx(ctx context.Context, tx *sql.Tx, lease *Lease) error {
	if lease == nil || lease.Token == "" {
		return ErrLeaseLost
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM background_job_leases WHERE `+leaseMatch, leaseArgs(lease)...)
	return leaseAffected(result, err)
}

// SettleTx ends a whole, non-reusable generation, including unowned retries.
// The domain must lock the business row, verify the key and commit its terminal
// transition in this transaction. For keys reused across attempts use RetireTx.
// Already settled jobs and retained dead letters need no further action.
func SettleTx(ctx context.Context, tx *sql.Tx, key Key) error {
	if key.Queue == "" || key.TenantID == "" || key.ID == "" {
		return errors.New("background job settlement requires queue, tenant and job key")
	}
	// A single DELETE follows a concurrent release to its tokenless retry row
	// and rechecks blocked_at if a concurrent failure wrote a dead letter.
	_, err := tx.ExecContext(ctx, `DELETE FROM background_job_leases
		WHERE (queue_kind,tenant_id,scope_id,job_key)=($1,$2,$3,$4) AND blocked_at IS NULL`,
		key.Queue, key.TenantID, key.ScopeID, key.ID)
	return err
}

// Release makes a normal wait or obsolete candidate available without
// recording a worker failure.
func (s *Store) Release(ctx context.Context, lease *Lease) error {
	settlement, cancel := SettlementContext(ctx)
	defer cancel()
	var released int
	err := s.db.QueryRowContext(settlement, `WITH released_unused AS (
		DELETE FROM background_job_leases WHERE `+leaseMatch+` AND attempts=0 RETURNING 1
	), released_retry AS (
		UPDATE background_job_leases SET lease_token=NULL, leased_until=NULL
		WHERE `+leaseMatch+` AND attempts>0 RETURNING 1
	)
	SELECT (SELECT count(*) FROM released_unused)+(SELECT count(*) FROM released_retry)`, leaseArgs(lease)...).Scan(&released)
	if err != nil {
		return err
	}
	if released != 1 {
		return ErrLeaseLost
	}
	return nil
}

func (s *Store) Fail(ctx context.Context, lease *Lease, reason string) (Failure, error) {
	settlement, cancel := SettlementContext(ctx)
	defer cancel()
	tx, err := s.db.BeginTx(settlement, nil)
	if err != nil {
		return Failure{}, err
	}
	defer tx.Rollback()
	failure, err := s.FailTx(settlement, tx, lease, reason)
	if err != nil {
		return Failure{}, err
	}
	return failure, tx.Commit()
}

// FailTx records a failure in the fresh outcome transaction. If the owner
// needs to persist a terminal domain result, it acquires the same domain locks
// first, then uses the returned blocked status in that transaction.
func (s *Store) FailTx(ctx context.Context, tx *sql.Tx, lease *Lease, reason string) (Failure, error) {
	prior, err := lockLiveLease(ctx, tx, lease)
	if err != nil {
		return Failure{}, err
	}
	outcome := Failure{Attempt: prior + 1, Blocked: prior+1 >= s.policy.MaxAttempts}
	if strings.TrimSpace(reason) == "" {
		reason = "worker_error"
	}
	var available time.Time
	err = tx.QueryRowContext(ctx, `UPDATE background_job_leases
		SET attempts=$6, available_at=clock_timestamp() + (CASE WHEN $7 THEN 0 ELSE $8::bigint END) * interval '1 microsecond',
			blocked_at=CASE WHEN $7 THEN clock_timestamp() END, failure_code=$9,lease_token=NULL,leased_until=NULL
		WHERE `+leaseMatch+` AND leased_until > clock_timestamp() RETURNING available_at`,
		append(leaseArgs(lease), outcome.Attempt, outcome.Blocked, s.policy.delay(prior).Microseconds(), reason)...).Scan(&available)
	if errors.Is(err, sql.ErrNoRows) {
		return Failure{}, ErrLeaseLost
	}
	if err != nil {
		return Failure{}, err
	}
	if !outcome.Blocked {
		outcome.NextAttemptAt = &available
	}
	return outcome, nil
}
