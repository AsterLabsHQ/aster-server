package outbox

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

const eventRelayLeaseDuration = 60 * time.Second

// LeaseEventRelay only considers the oldest unpublished event in each stream.
// available_at is the eligibility time, or the expiry while a lease is held.
// The database commits the lease before the caller contacts the broker.
func (s *Service) LeaseEventRelay(ctx context.Context) (*eventbusbiz.Lease, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}
	lease := eventbusbiz.Lease{Token: uuid.NewString()}
	event := &lease.Event
	err = conn.QueryRowContext(ctx, `WITH due AS (
		SELECT q.tenant_id, q.scope_kind, q.scope_id, q.stream_sequence
		FROM event_relay_queue q
		WHERE q.published_at IS NULL AND q.blocked_at IS NULL AND q.available_at <= statement_timestamp()
		AND NOT EXISTS (SELECT 1 FROM event_relay_queue older
			WHERE (older.tenant_id, older.scope_kind, older.scope_id) = (q.tenant_id, q.scope_kind, q.scope_id)
			AND older.stream_sequence < q.stream_sequence AND older.published_at IS NULL)
		ORDER BY q.available_at, q.tenant_id, q.scope_kind, q.scope_id, q.stream_sequence
		LIMIT 1 FOR UPDATE OF q SKIP LOCKED
	)
	UPDATE event_relay_queue q SET lease_token = $1,
		available_at = statement_timestamp() + $2::integer * interval '1 second',
		attempt_count = q.attempt_count + 1
	FROM due WHERE (q.tenant_id, q.scope_kind, q.scope_id, q.stream_sequence) = (due.tenant_id, due.scope_kind, due.scope_id, due.stream_sequence)
	RETURNING q.event_id, q.tenant_id, q.scope_kind, q.scope_id, q.event_type, q.schema_version, q.stream_sequence, q.occurred_at, q.attempt_count,
		COALESCE(q.trace_parent, ''), COALESCE(q.trace_state, '')`,
		lease.Token, int(eventRelayLeaseDuration/time.Second)).Scan(&event.EventID, &event.TenantID, &event.ScopeKind, &event.ScopeID,
		&event.Type, &event.SchemaVersion, &event.Sequence, &event.OccurredAt, &lease.Attempt, &lease.TraceParent, &lease.TraceState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	event.OccurredAt = event.OccurredAt.UTC()
	return &lease, nil
}

const activeEventRelayLease = `WHERE (tenant_id, scope_kind, scope_id, stream_sequence) = ($1, $2, $3, $4)
	AND lease_token::text = $5 AND published_at IS NULL AND available_at > clock_timestamp()`

func (s *Service) CompleteEventRelay(ctx context.Context, lease eventbusbiz.Lease) (bool, error) {
	conn, err := s.db()
	if err != nil {
		return false, err
	}
	event := lease.Event
	result, err := conn.ExecContext(ctx, `UPDATE event_relay_queue
		SET published_at = statement_timestamp(), lease_token = NULL `+activeEventRelayLease,
		event.TenantID, event.ScopeKind, event.ScopeID, event.Sequence, lease.Token)
	return relayLeaseChanged(result, err)
}

func (s *Service) RetryEventRelay(ctx context.Context, lease eventbusbiz.Lease) (bool, error) {
	conn, err := s.db()
	if err != nil {
		return false, err
	}
	event := lease.Event
	result, err := conn.ExecContext(ctx, `UPDATE event_relay_queue SET lease_token = NULL,
		available_at = statement_timestamp() + LEAST(300, 1 << LEAST(attempt_count - 1, 9)) * interval '1 second' `+activeEventRelayLease,
		event.TenantID, event.ScopeKind, event.ScopeID, event.Sequence, lease.Token)
	return relayLeaseChanged(result, err)
}

// BlockEventRelay retains the unpublished head for operator recovery and keeps
// its successors in order while other streams continue to publish.
func (s *Service) BlockEventRelay(ctx context.Context, lease eventbusbiz.Lease) (bool, error) {
	conn, err := s.db()
	if err != nil {
		return false, err
	}
	event := lease.Event
	result, err := conn.ExecContext(ctx, `UPDATE event_relay_queue SET lease_token = NULL,
		blocked_at = statement_timestamp(), blocked_reason = 'invalid_metadata' `+activeEventRelayLease,
		event.TenantID, event.ScopeKind, event.ScopeID, event.Sequence, lease.Token)
	return relayLeaseChanged(result, err)
}

func relayLeaseChanged(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed != 0, err
}
