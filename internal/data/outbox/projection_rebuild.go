package outbox

import (
	"context"
	"database/sql"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type EventProjectionRebuild struct {
	InboxEvents int64 `json:"inboxEvents"`
	CountRows   int64 `json:"countRows"`
}

// RebuildBrokerProjection reconciles the inbox with retained canonical history.
// A consumer may commit just before the relay acknowledges publication.
func (s *Service) RebuildBrokerProjection(ctx context.Context) (EventProjectionRebuild, error) {
	if s == nil || s.tx == nil {
		return EventProjectionRebuild{}, platformdb.ErrNilDB
	}
	var result EventProjectionRebuild
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		// Live projection writes insert into the inbox before updating counts.
		// Keep that lock order and exclude other writers until the replacement commits.
		if _, err := tx.ExecContext(ctx, `LOCK TABLE event_projection_inbox, event_projection_counts IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM event_projection_inbox i WHERE i.consumer=$1
			AND NOT EXISTS (SELECT 1 FROM event_relay_queue q
				WHERE (q.tenant_id,q.event_id,q.scope_kind,q.scope_id,q.stream_sequence,q.event_type,q.schema_version,q.occurred_at) =
				      (i.tenant_id,i.event_id,i.scope_kind,i.scope_id,i.sequence,i.event_type,i.schema_version,i.occurred_at))`, brokerEventProjection); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM event_projection_counts WHERE consumer=$1`, brokerEventProjection); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO event_projection_inbox
				(consumer, tenant_id, event_id, scope_kind, scope_id, sequence, event_type, schema_version, occurred_at)
			SELECT $1, tenant_id, event_id, scope_kind, scope_id, stream_sequence, event_type, schema_version, occurred_at
			FROM event_relay_queue WHERE published_at IS NOT NULL
			ON CONFLICT (consumer,tenant_id,scope_kind,event_id) DO NOTHING`, brokerEventProjection); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `WITH rebuilt_counts AS (
			INSERT INTO event_projection_counts
				(consumer, tenant_id, scope_kind, scope_id, event_type, event_count, latest_sequence)
			SELECT consumer, tenant_id, scope_kind, scope_id, event_type, count(*), max(sequence)
			FROM event_projection_inbox WHERE consumer=$1
			GROUP BY consumer, tenant_id, scope_kind, scope_id, event_type
			RETURNING 1
		)
		SELECT (SELECT count(*) FROM event_projection_inbox WHERE consumer=$1), (SELECT count(*) FROM rebuilt_counts)`, brokerEventProjection).
			Scan(&result.InboxEvents, &result.CountRows)
	})
	if err != nil {
		return EventProjectionRebuild{}, err
	}
	return result, nil
}
