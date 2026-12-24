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
	return queues.Observe(ctx, db, names, tenants, queues.Project, queues.WorkItem, queues.Planning, queues.Insights,
		queues.Asset, queues.Notification, queues.OpenPlatform, Automation)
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
