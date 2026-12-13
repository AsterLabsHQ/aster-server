package outbox

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// EventBacklogSnapshot reads aggregate pending counts and oldest unprocessed
// event age (in seconds) across event_outbox (active automation cursors) and
// event_relay_queue (unpublished broker relay entries).
//
// Both aggregates use one statement snapshot. It avoids transaction metrics
// because this query runs inside an OpenTelemetry metric collection callback.
func (s *Service) EventBacklogSnapshot(ctx context.Context) (telemetry.EventBacklogSnapshot, error) {
	db, err := s.db()
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	var snapshot telemetry.EventBacklogSnapshot
	err = db.QueryRowContext(ctx, `SELECT
		pending_relay.event_count, pending_relay.oldest_age_seconds,
		pending_automation.event_count, pending_automation.oldest_age_seconds
		FROM (
			SELECT count(*)::bigint AS event_count,
				COALESCE(GREATEST(0, EXTRACT(EPOCH FROM statement_timestamp() - min(occurred_at))), 0)::double precision AS oldest_age_seconds
			FROM event_relay_queue
			WHERE published_at IS NULL
		) pending_relay
		CROSS JOIN (
			SELECT count(*)::bigint AS event_count,
				COALESCE(GREATEST(0, EXTRACT(EPOCH FROM statement_timestamp() - min(event.occurred_at))), 0)::double precision AS oldest_age_seconds
			FROM automation_rules rule
			JOIN automation_rule_revisions r
				ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (rule.tenant_id, rule.project_id, rule.id, rule.current_revision)
				AND rule.deleted_at IS NULL
				AND r.trigger_event_type NOT IN ('work_item.date_reached', 'work_item.dwell_elapsed', 'automation.collection_scheduled', 'automation.recurring_scheduled')
			JOIN automation_rule_progress progress
				ON (progress.tenant_id, progress.project_id, progress.rule_id, progress.rule_revision) = (r.tenant_id, r.project_id, r.rule_id, r.revision)
			JOIN event_outbox event
				ON (event.tenant_id, event.project_id, event.event_type) = (r.tenant_id, r.project_id, r.trigger_event_type)
				AND event.customer_visible
			JOIN event_relay_queue relay ON
				(relay.tenant_id, relay.scope_kind, relay.scope_id, relay.event_id) =
				(event.tenant_id, 'project', event.project_id, event.event_id)
				AND relay.stream_sequence > progress.last_position
			JOIN audit_events audit
				ON audit.id = event.event_id
				AND `+EventOriginSQL+`
				AND (r.trigger_event_type <> 'work_item.created'
					OR COALESCE((r.trigger->>'includeImported')::boolean, false)
					OR COALESCE(audit.details->>'origin', '') <> 'import')
		) pending_automation`).
		Scan(&snapshot.Relay.Count, &snapshot.Relay.OldestAgeSeconds, &snapshot.Outbox.Count, &snapshot.Outbox.OldestAgeSeconds)
	if err != nil {
		return telemetry.EventBacklogSnapshot{}, err
	}
	return snapshot, nil
}
