package workitem

import (
	"context"
	"database/sql"
	"time"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// The event log orders commits, so the first pending sequence may not have the earliest time.
const sprintTrendProgressSQL = `SELECT s.base_time_zone, transaction_timestamp(),
		CASE WHEN progress.backfilled_at IS NOT NULL THEN COALESCE((
			SELECT min(q.occurred_at)
			FROM event_log_positions q
			JOIN audit_events ev ON (ev.tenant_id, ev.project_id, ev.id) = (q.tenant_id, q.scope_id, q.event_id)
			WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', $2)
			  AND q.stream_sequence > progress.last_sequence
			  AND q.event_type IN ('work_item.created', 'work_item.status_changed', 'work_item.workflow_migrated',
				'work_item.type_changed', 'work_item.terminated', 'work_item.resumed')
			  AND cardinality($3::text[]) > 0
			  AND ev.resource_type = 'work_item' AND ev.resource_id = ANY($3::text[])
		), transaction_timestamp()) END
	FROM active_projects p
	JOIN active_spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id)
	LEFT JOIN metric_status_span_progress progress ON (progress.tenant_id, progress.project_id) = (p.tenant_id, p.id)
	WHERE (p.tenant_id, p.id) = ($1, $2)`

func loadSprintTrendTx(ctx context.Context, tx *sql.Tx, access workitemtx.SprintAccess, report *workitemquery.SprintReport, entries []workitemquery.SprintScopeEntry) error {
	// The entries already passed the report's historical row policy in this snapshot.
	var ids []string
	for i, entry := range entries {
		if i == 0 || entry.Item.ID != entries[i-1].Item.ID {
			ids = append(ids, entry.Item.ID)
		}
	}
	var zone string
	var now time.Time
	var through *time.Time
	if err := tx.QueryRowContext(ctx, sprintTrendProgressSQL, access.TenantID, access.ProjectID, ids).Scan(&zone, &now, &through); err != nil {
		return err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return err
	}
	var history map[string][]workitemquery.SprintStatusSpan
	if len(ids) > 0 && report.Sprint.StartedAt != nil && through != nil {
		end := *through
		if closed := report.Sprint.CompletedAt; closed != nil && closed.Before(end) {
			end = *closed
		}
		if end.After(*report.Sprint.StartedAt) {
			history, err = sprintStatusSpansTx(ctx, tx, access, ids, *report.Sprint.StartedAt, end)
			if err != nil {
				return err
			}
		}
	}
	report.AddDailyTrend(loc, now, through, entries, history)
	return nil
}

func sprintStatusSpansTx(ctx context.Context, tx *sql.Tx, access workitemtx.SprintAccess, ids []string, start, end time.Time) (map[string][]workitemquery.SprintStatusSpan, error) {
	rows, err := tx.QueryContext(ctx, `SELECT record_id::text, entered_at, exited_at, status_category, synthetic
		FROM metric_work_item_status_spans span
		WHERE (tenant_id, project_id) = ($1, $2) AND record_id = ANY($3::uuid[])
		  AND entered_at < $5 AND (exited_at IS NULL OR exited_at >= $4)
		ORDER BY span.record_id, span.seq`, access.TenantID, access.ProjectID, ids, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := make(map[string][]workitemquery.SprintStatusSpan, len(ids))
	for rows.Next() {
		var id string
		var span workitemquery.SprintStatusSpan
		if err := rows.Scan(&id, &span.EnteredAt, &span.ExitedAt, &span.Category, &span.Synthetic); err != nil {
			return nil, err
		}
		history[id] = append(history[id], span)
	}
	return history, rows.Err()
}
