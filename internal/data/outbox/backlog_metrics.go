package outbox

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// EventBacklogSnapshot includes blocked, leased and backing-off relay entries.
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
		GREATEST(0, COALESCE(EXTRACT(EPOCH FROM statement_timestamp() - min(occurred_at)), 0))::double precision
		FROM event_relay_queue WHERE published_at IS NULL`).
		Scan(&snapshot.InboxQuarantine.Count, &snapshot.InboxQuarantine.OldestAgeSeconds,
			&snapshot.Relay.Count, &snapshot.Relay.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	return snapshot, nil
}
