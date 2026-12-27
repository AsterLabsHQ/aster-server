package outbox

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// EventBacklogSnapshot counts all unpublished messages (including leased,
// deferred and blocked heads) and quarantine entries that pause consumption.
func (s *Service) EventBacklogSnapshot(ctx context.Context) (telemetry.EventBacklogSnapshot, error) {
	db, err := s.db()
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	var snapshot telemetry.EventBacklogSnapshot
	err = db.QueryRowContext(ctx, `SELECT
		paused.count, GREATEST(0, EXTRACT(EPOCH FROM statement_timestamp() - paused.oldest))::double precision,
		pending.count, GREATEST(0, EXTRACT(EPOCH FROM statement_timestamp() - pending.oldest))::double precision
		FROM (SELECT count(*), min(failed_at) AS oldest FROM message_quarantine WHERE paused) AS paused
		CROSS JOIN (SELECT count(*), min(created_at) AS oldest FROM message_relay_queue WHERE published_at IS NULL) AS pending`).
		Scan(&snapshot.InboxQuarantine.Count, &snapshot.InboxQuarantine.OldestAgeSeconds,
			&snapshot.Relay.Count, &snapshot.Relay.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	return snapshot, nil
}
