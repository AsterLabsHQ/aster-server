// Package backlog reads worker queue counts for telemetry collection.
package backlog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// Observe reads only the selected queues. All sources and tenant slots share
// one snapshot and database clock, even if a queue moves to another process.
func Observe(ctx context.Context, db *sql.DB, queues, tenants []string) ([]telemetry.WorkerBacklogSample, error) {
	if len(queues) == 0 {
		return nil, nil
	}
	// Avoid registering or recording transaction instruments from inside OTel collection.
	tx, err := platformdb.BeginManaged(ctx, db, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var at time.Time
	if err := tx.QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&at); err != nil {
		return nil, err
	}
	var samples []telemetry.WorkerBacklogSample
	var uploads []string
	for i, queue := range queues {
		if slices.Contains(queues[:i], queue) {
			return nil, fmt.Errorf("duplicate backlog queue %q", queue)
		}
		switch queue {
		case "file_open", "file_seal", "file_verify", "file_expire", "file_gc":
			uploads = append(uploads, queue)
			continue
		}
		rows, err := queryQueue(ctx, tx.Tx, at, tenants, queue)
		if err != nil {
			return nil, err
		}
		batch, err := platformdb.ScanRows(rows, scanSample)
		if err != nil {
			return nil, err
		}
		samples = append(samples, batch...)
	}
	if len(uploads) > 0 {
		// Stage and expiry are mutually exclusive. Classify each upload once.
		rows, err := tx.QueryContext(ctx, inputsSQL+jobsSQL+uploadSQL+jobTotalsSQL, at, tenants, uploads)
		if err != nil {
			return nil, err
		}
		batch, err := platformdb.ScanRows(rows, scanSample)
		if err != nil {
			return nil, err
		}
		samples = append(samples, batch...)
	}
	return samples, nil
}

func scanSample(row platformdb.RowScanner) (telemetry.WorkerBacklogSample, error) {
	var sample telemetry.WorkerBacklogSample
	err := row.Scan(&sample.Queue, &sample.TenantSlot, &sample.State, &sample.Count, &sample.OldestDueAgeSeconds)
	return sample, err
}

// Keep statements static. Even a branch suppressed by a SQL predicate would
// still require read access to a queue that has already been handed off.
func queryQueue(ctx context.Context, tx *sql.Tx, at time.Time, tenants []string, queue string) (*sql.Rows, error) {
	names := []string{queue}
	switch queue {
	case "workflow_upgrade":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+`
			SELECT 'workflow_upgrade',tenant_id,project_id,definition_revision::text,available_at
			FROM project_workflow_upgrade_jobs WHERE state='pending'`+jobTotalsSQL, at, tenants, names)
	case "record_node_intent":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+`
			SELECT 'record_node_intent',tenant_id,project_id,id::text,next_attempt_at
			FROM record_node_intents WHERE state='pending' AND next_attempt_at IS NOT NULL`+jobTotalsSQL, at, tenants, names)
	case "cross_space_sync":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+`
			SELECT 'cross_space_sync',tenant_id,target_project_id,id,next_attempt_at
			FROM cross_space_sync_jobs WHERE status='pending'`+jobTotalsSQL, at, tenants, names)
	case "cross_project_node_start":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+`
			SELECT 'cross_project_node_start',tenant_id,project_id,id::text,ready_at
			FROM cross_project_node_start_jobs`+jobTotalsSQL, at, tenants, names)
	case "work_item_type_reuse":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+`
			SELECT 'work_item_type_reuse',tenant_id,target_project_id,
				CASE WHEN isfinite(next_attempt_at) THEN id||':'||((extract(epoch FROM next_attempt_at)*1000000)::bigint)::text END,
				CASE WHEN state IN ('active','blocked') THEN next_attempt_at END
			FROM work_item_type_reuses WHERE next_attempt_at IS NOT NULL`+jobTotalsSQL, at, tenants, names)
	case "record_import":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+`
			SELECT 'record_import',tenant_id,project_id,id::text,
				CASE WHEN expires_at>$1::timestamptz THEN greatest(queued_at,available_at) END
			FROM record_import_sessions WHERE queued_at IS NOT NULL AND status IN ('pending','running')`+jobTotalsSQL, at, tenants, names)
	case "file_reconcile":
		return tx.QueryContext(ctx, inputsSQL+entriesSQL+leaseSQL+totalsSQL, at, tenants, names)
	case "webhook_delivery":
		return tx.QueryContext(ctx, inputsSQL+deliveriesSQL+`
			SELECT 'webhook_delivery',tenant_id,status,coalesce(next_attempt_at,last_due_at),lease_expires_at
			FROM event_webhook_deliveries WHERE status IN ('pending','retrying','leased')`+deliveryTotalsSQL, at, tenants, names)
	case "notification_channel_delivery":
		return tx.QueryContext(ctx, inputsSQL+deliveriesSQL+`
			SELECT 'notification_channel_delivery',tenant_id,status,coalesce(next_attempt_at,last_due_at),lease_expires_at
			FROM notification_channel_deliveries WHERE status IN ('pending','retrying','leased')`+deliveryTotalsSQL, at, tenants, names)
	case "automation_event":
		return tx.QueryContext(ctx, inputsSQL+jobsSQL+automation.EventBacklogSQL+jobTotalsSQL, at, tenants, names)
	case "automation_deadline", "automation_recurring_deadline", "automation_dwell", "automation_collection", "automation_metric_digest":
		return querySchedule(ctx, tx, at, tenants, queue)
	default:
		return nil, fmt.Errorf("unknown backlog queue %q", queue)
	}
}

func querySchedule(ctx context.Context, tx *sql.Tx, at time.Time, tenants []string, queue string) (*sql.Rows, error) {
	var row *sql.Row
	if queue == "automation_collection" {
		row = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM (`+automation.CollectionBacklogTargetsSQL+`) t WHERE t.queue=$1)`, queue)
	} else {
		row = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM (`+automation.ScheduledBacklogTargetsSQL+`) t WHERE t.queue=$1)`, queue)
	}
	var active bool
	if err := row.Scan(&active); err != nil {
		return nil, err
	}
	if !active {
		return tx.QueryContext(ctx, inputsSQL+entriesSQL+leaseSQL+totalsSQL, at, tenants, []string{queue})
	}
	scopes := automationmodel.ExecutorScopes()
	switch queue {
	case "automation_deadline":
		return tx.QueryContext(ctx, scheduleSQL+automation.DeadlineBacklogSQL+jobTotalsSQL, at, scopes, tenants, queue)
	case "automation_recurring_deadline":
		return tx.QueryContext(ctx, scheduleSQL+automation.RecurringDeadlineBacklogSQL+jobTotalsSQL, at, scopes, tenants, queue)
	case "automation_dwell":
		return tx.QueryContext(ctx, scheduleSQL+automation.DwellBacklogSQL+jobTotalsSQL, at, scopes, tenants, queue)
	case "automation_collection":
		return tx.QueryContext(ctx, scheduleSQL+automation.CollectionBacklogSQL+jobTotalsSQL, at, scopes, tenants, queue)
	case "automation_metric_digest":
		return tx.QueryContext(ctx, scheduleSQL+automation.MetricDigestBacklogSQL+jobTotalsSQL, at, scopes, tenants, queue)
	default:
		return nil, fmt.Errorf("unknown scheduled backlog queue %q", queue)
	}
}

const (
	inputsSQL     = `WITH inputs AS (SELECT $2::text[] AS tenant_ids, $3::text[] AS names), `
	jobsSQL       = `scheduled(queue,tenant_id,scope_id,job_key,due_at) AS (`
	scheduleSQL   = `WITH inputs AS (SELECT $3::text[] AS tenant_ids, ARRAY[$4::text] AS names), ` + jobsSQL
	entriesSQL    = `entries(queue,tenant_id,outcome,due_at) AS (`
	deliveriesSQL = `deliveries(queue,tenant_id,status,due_at,lease_expires_at) AS (`
)

// Claims and renewals move the polling hint job_ready_at to the lease end.
// Keep the original stage time and let the lease postpone failed attempts.
const uploadSQL = `SELECT q.queue,u.tenant_id,u.project_id,u.id::text,
		CASE q.queue WHEN 'file_expire' THEN u.expires_at
			WHEN 'file_gc' THEN u.delete_after
			ELSE u.stage_due_at END
	FROM file_uploads u CROSS JOIN LATERAL (SELECT CASE
		WHEN u.state='discarding' THEN 'file_gc'
		WHEN u.expires_at<=$1::timestamptz THEN 'file_expire'
		WHEN u.state='opening' THEN 'file_open'
		WHEN u.state='sealing' THEN 'file_seal'
		WHEN u.state='verifying' THEN 'file_verify' END AS queue) q
	WHERE u.state NOT IN ('committed','discarded') AND q.queue=ANY($3::text[])
		AND (q.queue<>'file_gc' OR (u.delete_after<=$1::timestamptz AND u.job_ready_at IS NOT NULL))`

// Lease retries can postpone a job's due time. An event rule's head keeps
// aging from its occurrence until the cursor moves, even during backoff.
const jobTotalsSQL = `), ` + entriesSQL + `
		SELECT s.queue,s.tenant_id,'queued',CASE WHEN s.queue='automation_event' THEN s.due_at
			WHEN s.due_at IS NOT NULL AND l.blocked_at IS NULL
			THEN greatest(s.due_at,CASE WHEN l.attempts>0 THEN l.available_at END) END
		FROM scheduled s LEFT JOIN background_job_leases l
			ON (l.queue_kind,l.tenant_id,l.scope_id,l.job_key)=(s.queue,s.tenant_id,s.scope_id,s.job_key)
		UNION ALL ` + leaseSQL + totalsSQL

const leaseSQL = `SELECT l.queue_kind,l.tenant_id,states.outcome,l.available_at
		FROM background_job_leases l CROSS JOIN LATERAL (VALUES
			('queued',l.queue_kind='file_reconcile' AND l.blocked_at IS NULL),
			('running',l.leased_until>$1::timestamptz),
			('retry_pending',l.attempts>0 AND l.blocked_at IS NULL AND coalesce(l.leased_until<=$1::timestamptz,true)),
			('dead_letter',l.blocked_at IS NOT NULL)
		) states(outcome,include) WHERE states.include AND l.queue_kind IN (SELECT unnest(names) FROM inputs)`

const deliveryTotalsSQL = `), ` + entriesSQL + `
		SELECT d.queue,d.tenant_id,states.outcome,d.due_at
		FROM deliveries d CROSS JOIN LATERAL (VALUES
			('queued',true),('running',d.lease_expires_at>$1::timestamptz),('retry_pending',d.status='retrying')
		) states(outcome,include) WHERE states.include
		UNION ALL SELECT queue_kind,tenant_id,'circuit_open',NULL FROM job_delivery_scopes
			WHERE blocked_until>$1::timestamptz AND queue_kind=ANY($3::text[])` + totalsSQL

const totalsSQL = `), buckets AS (
		SELECT queue,coalesce(array_position((SELECT tenant_ids FROM inputs),tenant_id),-1) AS slot,outcome,due_at FROM entries
	), totals AS (
		SELECT queue,coalesce(slot,0) AS slot,outcome,count(*) AS jobs,
			min(due_at) FILTER (WHERE outcome='queued' AND isfinite(due_at) AND due_at<=$1::timestamptz) AS oldest
		FROM buckets GROUP BY GROUPING SETS ((queue,slot,outcome),(queue,outcome))
	), dimensions AS (
		SELECT queue,slot,outcome FROM unnest((SELECT names FROM inputs)) AS queues(queue)
		CROSS JOIN generate_series(CASE WHEN cardinality((SELECT tenant_ids FROM inputs))>0 THEN -1 ELSE 0 END,
			coalesce(cardinality((SELECT tenant_ids FROM inputs)),0)) AS slots(slot)
		CROSS JOIN unnest(ARRAY['queued','running','retry_pending','dead_letter','circuit_open']) AS states(outcome)
		WHERE outcome<>'circuit_open' OR queue IN ('webhook_delivery','notification_channel_delivery')
	)
	SELECT queue,slot,outcome,coalesce(jobs,0),
		coalesce(extract(epoch FROM $1::timestamptz-oldest),0)::double precision
	FROM dimensions LEFT JOIN totals USING (queue,slot,outcome)`
