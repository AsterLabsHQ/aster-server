package outbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

const messageRelayLeaseDuration = 60 * time.Second

// LeaseMessageRelay claims only the oldest unpublished message of a stream.
// During the lease, available_at records its expiry.
func (s *Service) LeaseMessageRelay(ctx context.Context) (*eventbusbiz.MessageLease, error) {
	conn, err := s.db()
	if err != nil {
		return nil, err
	}
	lease := eventbusbiz.MessageLease{Token: uuid.NewString()}
	var headers, digest []byte
	err = conn.QueryRowContext(ctx, `WITH due AS (
		SELECT q.tenant_id, q.source, q.destination, q.partition_key, q.stream_sequence, q.event_id
		FROM message_relay_queue q
		WHERE q.published_at IS NULL AND q.blocked_at IS NULL AND q.available_at <= statement_timestamp()
		AND NOT EXISTS (SELECT 1 FROM message_relay_queue older
			WHERE (older.tenant_id, older.source, older.destination, older.partition_key) =
				(q.tenant_id, q.source, q.destination, q.partition_key)
			AND older.stream_sequence < q.stream_sequence AND older.published_at IS NULL)
		ORDER BY q.available_at, q.tenant_id, q.source, q.destination, q.partition_key, q.stream_sequence
		LIMIT 1 FOR UPDATE OF q SKIP LOCKED
	)
	UPDATE message_relay_queue q SET lease_token = $1,
		available_at = statement_timestamp() + $2::integer * interval '1 second',
		attempt_count = q.attempt_count + 1
	FROM due JOIN message_outbox o USING (tenant_id, source, destination, partition_key, event_id)
	WHERE (q.tenant_id, q.source, q.destination, q.partition_key, q.stream_sequence) =
		(due.tenant_id, due.source, due.destination, due.partition_key, due.stream_sequence)
	RETURNING q.tenant_id, q.source, q.destination, q.partition_key, q.stream_sequence, q.event_id,
		q.attempt_count, COALESCE(q.trace_parent, ''), COALESCE(q.trace_state, ''),
		o.partition_key, o.headers, o.payload, o.digest`,
		lease.Token, int(messageRelayLeaseDuration/time.Second)).Scan(
		&lease.TenantID, &lease.Source, &lease.Destination, &lease.PartitionKey, &lease.StreamSequence, &lease.EventID,
		&lease.Attempt, &lease.TraceParent, &lease.TraceState, &lease.Record.Key, &headers, &lease.Record.Payload, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lease.Digest = [sha256.Size]byte(digest)
	if err := json.Unmarshal(headers, &lease.Record.Headers); err != nil {
		// Let the relay block this stream instead of repeatedly failing the lease.
		lease.Record.Headers = nil
	}
	return &lease, nil
}

const activeMessageRelayLease = `WHERE (tenant_id, source, destination, partition_key, stream_sequence) = ($1, $2, $3, $4, $5)
	AND lease_token::text = $6 AND published_at IS NULL AND available_at > clock_timestamp()`

func (s *Service) CompleteMessageRelay(ctx context.Context, lease eventbusbiz.MessageLease) (bool, error) {
	conn, err := s.db()
	if err != nil {
		return false, err
	}
	result, err := conn.ExecContext(ctx, `UPDATE message_relay_queue
		SET published_at = statement_timestamp(), lease_token = NULL `+activeMessageRelayLease,
		lease.TenantID, lease.Source, lease.Destination, lease.PartitionKey, lease.StreamSequence, lease.Token)
	return relayLeaseChanged(result, err)
}

func (s *Service) RetryMessageRelay(ctx context.Context, lease eventbusbiz.MessageLease) (bool, error) {
	conn, err := s.db()
	if err != nil {
		return false, err
	}
	result, err := conn.ExecContext(ctx, `UPDATE message_relay_queue SET lease_token = NULL,
		available_at = statement_timestamp() + LEAST(300, 1 << LEAST(attempt_count - 1, 9)) * interval '1 second' `+activeMessageRelayLease,
		lease.TenantID, lease.Source, lease.Destination, lease.PartitionKey, lease.StreamSequence, lease.Token)
	return relayLeaseChanged(result, err)
}

func (s *Service) BlockMessageRelay(ctx context.Context, lease eventbusbiz.MessageLease, reason string) (bool, error) {
	conn, err := s.db()
	if err != nil {
		return false, err
	}
	result, err := conn.ExecContext(ctx, `UPDATE message_relay_queue SET lease_token = NULL,
		blocked_at = statement_timestamp(), blocked_reason = $7 `+activeMessageRelayLease,
		lease.TenantID, lease.Source, lease.Destination, lease.PartitionKey, lease.StreamSequence, lease.Token, reason)
	return relayLeaseChanged(result, err)
}

func relayLeaseChanged(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed != 0, err
}
