package outbox

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// EventBacklogSnapshot includes blocked, leased and backing-off relay entries.
// The v1 projection advances past quarantine, so InboxQuarantine stays zero.
func (s *Service) EventBacklogSnapshot(ctx context.Context) (telemetry.EventBacklogSnapshot, error) {
	db, err := s.db()
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	var snapshot telemetry.EventBacklogSnapshot
	err = db.QueryRowContext(ctx, `SELECT count(*),
		GREATEST(0, COALESCE(EXTRACT(EPOCH FROM statement_timestamp() - min(occurred_at)), 0))::double precision
		FROM event_relay_queue WHERE published_at IS NULL`).
		Scan(&snapshot.Relay.Count, &snapshot.Relay.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	return snapshot, nil
}
