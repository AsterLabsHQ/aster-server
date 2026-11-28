package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const maxEventRelayBlockedHeadSamples = 20

type EventPipelineInspection struct {
	SampledAt  time.Time                           `json:"sampledAt"`
	Relay      EventRelayInspection                `json:"relay"`
	Projection EventProjectionQuarantineInspection `json:"projection"`
}

type EventRelayInspection struct {
	PendingEvents           int64                   `json:"pendingEvents"`
	OldestPendingOccurredAt *time.Time              `json:"oldestPendingOccurredAt,omitempty"`
	OldestPendingAgeSeconds *int64                  `json:"oldestPendingAgeSeconds,omitempty"`
	Heads                   EventRelayHeadCounts    `json:"heads"`
	BlockedHeads            []EventRelayBlockedHead `json:"blockedHeads"`
}

type EventRelayHeadCounts struct {
	Ready        int64 `json:"ready"`
	Leased       int64 `json:"leased"`
	RetryWaiting int64 `json:"retryWaiting"`
	Blocked      int64 `json:"blocked"`
}

type EventRelayBlockReason string

const EventRelayBlockInvalidMetadata EventRelayBlockReason = "invalid_metadata"

type EventRelayBlockedHead struct {
	TenantID  string                `json:"tenantId"`
	ScopeKind string                `json:"scopeKind"`
	ScopeID   string                `json:"scopeId"`
	Sequence  int64                 `json:"sequence"`
	EventID   string                `json:"eventId"`
	Reason    EventRelayBlockReason `json:"reason"`
	BlockedAt time.Time             `json:"blockedAt"`
}

type EventProjectionQuarantineInspection struct {
	Consumer          string                          `json:"consumer"`
	Topic             string                          `json:"topic"`
	QuarantinedEvents int64                           `json:"quarantinedEvents"`
	Reasons           EventProjectionQuarantineCounts `json:"reasons"`
}

type EventProjectionQuarantineCounts struct {
	InvalidEnvelope  int64 `json:"invalid_envelope"`
	InvalidKey       int64 `json:"invalid_key"`
	IdentityConflict int64 `json:"identity_conflict"`
	OutsideHistory   int64 `json:"outside_history"`
}

// InspectEventPipeline takes an operator snapshot. The database's relay queue
// includes all tenants and both scope kinds. Quarantine is specific to the
// supplied topic and the activity projector's consumer identity.
func (s *Store) InspectEventPipeline(ctx context.Context, topic string) (EventPipelineInspection, error) {
	if !brokerStreamName.MatchString(topic) || topic == "." || topic == ".." {
		return EventPipelineInspection{}, errors.New("invalid broker event topic")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return EventPipelineInspection{}, err
	}
	defer tx.Rollback()
	var inspection EventPipelineInspection
	var oldest sql.NullTime
	var age int64
	err = tx.QueryRowContext(ctx, `SELECT statement_timestamp(), pending.event_count, pending.oldest_at,
		GREATEST(0, floor(EXTRACT(EPOCH FROM statement_timestamp() - pending.oldest_at)))::bigint
		FROM (SELECT count(*) AS event_count, min(occurred_at) AS oldest_at
			FROM event_relay_queue WHERE published_at IS NULL) pending`).
		Scan(&inspection.SampledAt, &inspection.Relay.PendingEvents, &oldest, &age)
	if err != nil {
		return EventPipelineInspection{}, err
	}
	inspection.SampledAt = inspection.SampledAt.UTC()
	if oldest.Valid {
		occurredAt := oldest.Time.UTC()
		inspection.Relay.OldestPendingOccurredAt = &occurredAt
		inspection.Relay.OldestPendingAgeSeconds = &age
	}

	heads := &inspection.Relay.Heads
	var blockedSample []byte
	err = tx.QueryRowContext(ctx, eventRelayInspectHeadsSQL, inspection.SampledAt, maxEventRelayBlockedHeadSamples).
		Scan(&heads.Ready, &heads.Leased, &heads.RetryWaiting, &heads.Blocked, &blockedSample)
	if err != nil {
		return EventPipelineInspection{}, err
	}
	if err := json.Unmarshal(blockedSample, &inspection.Relay.BlockedHeads); err != nil {
		return EventPipelineInspection{}, err
	}
	for i := range inspection.Relay.BlockedHeads {
		head := &inspection.Relay.BlockedHeads[i]
		head.BlockedAt = head.BlockedAt.UTC()
	}

	projection := &inspection.Projection
	projection.Consumer, projection.Topic = brokerEventProjection, topic
	err = tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE reason = 'invalid_envelope'),
		count(*) FILTER (WHERE reason = 'invalid_key'), count(*) FILTER (WHERE reason = 'identity_conflict'),
		count(*) FILTER (WHERE reason = 'outside_history')
		FROM event_projection_quarantine WHERE (consumer, stream) = ($1, $2)`, projection.Consumer, topic).
		Scan(&projection.QuarantinedEvents, &projection.Reasons.InvalidEnvelope,
			&projection.Reasons.InvalidKey, &projection.Reasons.IdentityConflict, &projection.Reasons.OutsideHistory)
	if err != nil {
		return EventPipelineInspection{}, err
	}
	return inspection, tx.Commit()
}

// Select the first unpublished sequence even if it is blocked, leased or not
// due. The ordering and predicate match event_relay_pending_by_stream.
const eventRelayInspectHeadsSQL = `WITH heads AS MATERIALIZED (
	SELECT DISTINCT ON (tenant_id, scope_kind, scope_id)
		tenant_id, scope_kind, scope_id, stream_sequence, event_id,
		available_at, lease_token IS NOT NULL AS has_lease, blocked_at, blocked_reason
	FROM event_relay_queue WHERE published_at IS NULL
	ORDER BY tenant_id, scope_kind, scope_id, stream_sequence
), blocked_sample AS (
	SELECT tenant_id, scope_kind, scope_id, stream_sequence, event_id, blocked_at, blocked_reason
	FROM heads WHERE blocked_at IS NOT NULL
	ORDER BY blocked_at, tenant_id, scope_kind, scope_id, stream_sequence LIMIT $2
)
SELECT count(*) FILTER (WHERE blocked_at IS NULL AND available_at <= $1),
	count(*) FILTER (WHERE blocked_at IS NULL AND available_at > $1 AND has_lease),
	count(*) FILTER (WHERE blocked_at IS NULL AND available_at > $1 AND NOT has_lease),
	count(*) FILTER (WHERE blocked_at IS NOT NULL),
	(SELECT COALESCE(jsonb_agg(jsonb_build_object(
		'tenantId', tenant_id, 'scopeKind', scope_kind, 'scopeId', scope_id,
		'sequence', stream_sequence, 'eventId', event_id, 'reason', blocked_reason, 'blockedAt', blocked_at
	) ORDER BY blocked_at, tenant_id, scope_kind, scope_id, stream_sequence), '[]'::jsonb) FROM blocked_sample)
FROM heads`
