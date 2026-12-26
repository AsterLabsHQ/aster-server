// Package backlog reads worker queue counts for telemetry collection.
package backlog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/query/backlog/queues"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// Observe combines all readers for the legacy ones process only. Independent
// services pass only their own reader to queues.Observe.
func Observe(ctx context.Context, db *sql.DB, names, tenants []string) ([]telemetry.WorkerBacklogSample, error) {
	return queues.Observe(ctx, db, names, tenants, queues.Project, queues.WorkItem, queues.Planning, Insights,
		queues.Asset, queues.Notification, queues.OpenPlatform, Automation)
}

// Insights stays in the legacy collector while status spans depend on projects.
func Insights(ctx context.Context, s *queues.Snapshot) error {
	if names := s.Take("work_item_status_spans"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, queues.JobInputsSQL+`
			SELECT 'work_item_status_spans',p.tenant_id,p.id,
				CASE WHEN progress.backfilled_at IS NULL THEN 'records:'||coalesce(progress.backfill_after_record_id::text,'')
					ELSE 'events:'||progress.last_sequence END,
				CASE WHEN progress.backfilled_at IS NULL THEN coalesce(progress.updated_at,p.created_at) ELSE pending.occurred_at END
			FROM projects p
			LEFT JOIN metric_status_span_progress progress ON (progress.tenant_id,progress.project_id)=(p.tenant_id,p.id)
			LEFT JOIN LATERAL (SELECT min(next.occurred_at) AS occurred_at
				FROM unnest(ARRAY['work_item.created','work_item.status_changed','work_item.workflow_migrated','work_item.type_changed']) AS kind(name)
				CROSS JOIN LATERAL (SELECT relay.occurred_at FROM event_relay_queue relay
					WHERE (relay.tenant_id,relay.scope_kind,relay.scope_id,relay.event_type)=(p.tenant_id,'project',p.id,kind.name)
						AND relay.stream_sequence>progress.last_sequence
					ORDER BY relay.stream_sequence LIMIT 1) next) pending ON true
			WHERE p.deleted_at IS NULL AND (progress.backfilled_at IS NULL OR pending.occurred_at IS NOT NULL)`+queues.JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

// Automation is restricted to the legacy ones entry point while scheduled
// candidates still require tables outside the project service.
func Automation(ctx context.Context, s *queues.Snapshot) error {
	if names := s.Take("automation_event"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, queues.JobInputsSQL+automation.EventBacklogSQL+queues.JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	names := s.Take("automation_deadline", "automation_recurring_deadline", "automation_dwell", "automation_collection", "automation_metric_digest")
	if len(names) == 0 {
		return nil
	}
	active, err := activeSchedules(ctx, s.Tx, names)
	if err != nil {
		return err
	}
	var idle []string
	for _, name := range names {
		if !slices.Contains(active, name) {
			idle = append(idle, name)
			continue
		}
		if err := s.Collect(querySchedule(ctx, s, name)); err != nil {
			return err
		}
	}
	// Idle queues can still have outstanding leases. Report those and zero
	// series together without planning any of the candidate scans.
	if len(idle) > 0 {
		return s.Collect(s.Tx.QueryContext(ctx, queues.LeasesSQL, s.At, s.Tenants, idle))
	}
	return nil
}

func activeSchedules(ctx context.Context, tx *sql.Tx, names []string) ([]string, error) {
	var rows *sql.Rows
	var err error
	if slices.Contains(names, "automation_collection") {
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT queue FROM (`+automation.CollectionBacklogTargetsSQL+`) t WHERE queue=ANY($1::text[])`, names)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT queue FROM (`+automation.ScheduledBacklogTargetsSQL+`) t WHERE queue=ANY($1::text[])`, names)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var queue string
		err := row.Scan(&queue)
		return queue, err
	})
}

const scheduleSQL = `WITH inputs AS (SELECT $3::text[] AS tenant_ids, ARRAY[$4::text] AS names), ` + queues.JobsSQL

func querySchedule(ctx context.Context, s *queues.Snapshot, queue string) (*sql.Rows, error) {
	scopes := automationmodel.ExecutorScopes()
	switch queue {
	case "automation_deadline":
		return s.Tx.QueryContext(ctx, scheduleSQL+automation.DeadlineBacklogSQL+queues.JobTotalsSQL, s.At, scopes, s.Tenants, queue)
	case "automation_recurring_deadline":
		return s.Tx.QueryContext(ctx, scheduleSQL+automation.RecurringDeadlineBacklogSQL+queues.JobTotalsSQL, s.At, scopes, s.Tenants, queue)
	case "automation_dwell":
		return s.Tx.QueryContext(ctx, scheduleSQL+automation.DwellBacklogSQL+queues.JobTotalsSQL, s.At, scopes, s.Tenants, queue)
	case "automation_collection":
		return s.Tx.QueryContext(ctx, scheduleSQL+automation.CollectionBacklogSQL+queues.JobTotalsSQL, s.At, scopes, s.Tenants, queue)
	case "automation_metric_digest":
		return s.Tx.QueryContext(ctx, scheduleSQL+automation.MetricDigestBacklogSQL+queues.JobTotalsSQL, s.At, scopes, s.Tenants, queue)
	default:
		return nil, fmt.Errorf("unknown scheduled backlog queue %q", queue)
	}
}
