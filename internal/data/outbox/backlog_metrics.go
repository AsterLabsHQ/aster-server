package outbox

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// EventBacklogSnapshot includes blocked, leased and backing-off entries of both relay queues.
// Only paused v2 records block their partition. The v1 projection skips quarantine.
func (s *Service) EventBacklogSnapshot(ctx context.Context) (telemetry.EventBacklogSnapshot, error) {
	db, err := s.db()
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	var snapshot telemetry.EventBacklogSnapshot
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM event_projection_quarantine_v2 WHERE paused),
		(SELECT GREATEST(0, COALESCE(EXTRACT(EPOCH FROM statement_timestamp() - min(failed_at)), 0))::double precision
			FROM event_projection_quarantine_v2 WHERE paused),
		count(*),
		GREATEST(0, COALESCE(EXTRACT(EPOCH FROM statement_timestamp() - min(since)), 0))::double precision
		FROM (SELECT occurred_at AS since FROM event_relay_queue WHERE published_at IS NULL
			UNION ALL SELECT created_at FROM event_relay_queue_v2 WHERE published_at IS NULL) AS pending`).
		Scan(&snapshot.InboxQuarantine.Count, &snapshot.InboxQuarantine.OldestAgeSeconds,
			&snapshot.Relay.Count, &snapshot.Relay.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	return snapshot, nil
}
