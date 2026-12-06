package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/platform/telemetry"
)

// EventBacklogSnapshot reads aggregate pending counts and oldest unprocessed
// event age (in seconds) across event_outbox (active automation cursors) and
// event_relay_queue (unpublished broker relay entries).
//
// It executes strictly read-only SQL inside a REPEATABLE READ transaction and
// returns only low-cardinality aggregate metrics (never tenant/project IDs).
func (s *Store) EventBacklogSnapshot(ctx context.Context) (telemetry.EventBacklogSnapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	defer tx.Rollback()

	var snapshot telemetry.EventBacklogSnapshot
	err = tx.QueryRowContext(ctx, `SELECT count(*)::bigint,
		COALESCE(GREATEST(0, EXTRACT(EPOCH FROM statement_timestamp() - min(occurred_at))), 0)::double precision
		FROM event_relay_queue
		WHERE published_at IS NULL`).
		Scan(&snapshot.Relay.Count, &snapshot.Relay.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}

	err = tx.QueryRowContext(ctx, `SELECT count(*)::bigint,
		COALESCE(GREATEST(0, EXTRACT(EPOCH FROM statement_timestamp() - min(event.occurred_at))), 0)::double precision
		FROM automation_rules rule
		JOIN automation_rule_revisions r
			ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (rule.tenant_id, rule.project_id, rule.id, rule.current_revision)
			AND rule.deleted_at IS NULL
			AND r.trigger_event_type NOT IN ('work_item.date_reached', 'work_item.dwell_elapsed', 'automation.collection_scheduled', 'automation.recurring_scheduled')
		JOIN automation_rule_progress progress
			ON (progress.tenant_id, progress.project_id, progress.rule_id, progress.rule_revision) = (r.tenant_id, r.project_id, r.rule_id, r.revision)
		JOIN event_outbox event
			ON (event.tenant_id, event.project_id, event.event_type) = (r.tenant_id, r.project_id, r.trigger_event_type)
			AND event.position > progress.last_position
			AND event.customer_visible
		JOIN audit_events audit
			ON audit.id = event.event_id
			AND `+automationkit.EventOriginSQL+`
			AND (r.trigger_event_type <> 'work_item.created'
				OR COALESCE((r.trigger->>'includeImported')::boolean, false)
				OR COALESCE(audit.details->>'origin', '') <> 'import')`).
		Scan(&snapshot.Outbox.Count, &snapshot.Outbox.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}

	if err := tx.Commit(); err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	return snapshot, nil
}
