package store

import "context"

type EventProjectionRebuild struct {
	InboxEvents int64 `json:"inboxEvents"`
	CountRows   int64 `json:"countRows"`
}

// RebuildBrokerProjection replaces the activity projection with the retained
// published database history. Pending relay rows will be projected normally.
func (s *Store) RebuildBrokerProjection(ctx context.Context) (EventProjectionRebuild, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return EventProjectionRebuild{}, err
	}
	defer tx.Rollback()

	// Live projection writes insert into the inbox before updating counts.
	// Keep that lock order and exclude other writers until the replacement commits.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE event_projection_inbox, event_projection_counts IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return EventProjectionRebuild{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_projection_inbox WHERE consumer=$1`, brokerEventProjection); err != nil {
		return EventProjectionRebuild{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_projection_counts WHERE consumer=$1`, brokerEventProjection); err != nil {
		return EventProjectionRebuild{}, err
	}

	var result EventProjectionRebuild
	err = tx.QueryRowContext(ctx, `WITH rebuilt_inbox AS (
		INSERT INTO event_projection_inbox
			(consumer, tenant_id, event_id, scope_kind, scope_id, sequence, event_type, schema_version, occurred_at)
		SELECT $1, tenant_id, event_id, scope_kind, scope_id, stream_sequence, event_type, schema_version, occurred_at
		FROM event_relay_queue WHERE published_at IS NOT NULL
		RETURNING consumer, tenant_id, scope_kind, scope_id, sequence, event_type
	), rebuilt_counts AS (
		INSERT INTO event_projection_counts
			(consumer, tenant_id, scope_kind, scope_id, event_type, event_count, latest_sequence)
		SELECT consumer, tenant_id, scope_kind, scope_id, event_type, count(*), max(sequence)
		FROM rebuilt_inbox
		GROUP BY consumer, tenant_id, scope_kind, scope_id, event_type
		RETURNING 1
	)
	SELECT (SELECT count(*) FROM rebuilt_inbox), (SELECT count(*) FROM rebuilt_counts)`, brokerEventProjection).
		Scan(&result.InboxEvents, &result.CountRows)
	if err != nil {
		return EventProjectionRebuild{}, err
	}
	if err := tx.Commit(); err != nil {
		return EventProjectionRebuild{}, err
	}
	return result, nil
}
