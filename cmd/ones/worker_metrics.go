package main

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/domain/automation"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/telemetry"
)

// One snapshot and one database clock cover the schedule check, candidate
// selection, retry eligibility and all tenant slots.
func observeWorkerBacklog(ctx context.Context, db *sql.DB, tenants []string) ([]telemetry.WorkerBacklogSample, error) {
	// Avoid registering or recording transaction instruments from inside OTel collection.
	tx, err := platformdb.BeginManaged(ctx, db, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var at time.Time
	var scheduled bool
	if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp(), EXISTS(`+automation.ScheduledBacklogTargetsSQL+`)`).Scan(&at, &scheduled); err != nil {
		return nil, err
	}
	var rows *sql.Rows
	queues := telemetry.WorkerBacklogQueues()
	if scheduled {
		rows, err = tx.QueryContext(ctx, `WITH inputs AS (SELECT $3::text[] AS tenant_ids, $4::text[] AS names), `+
			workerQueueSQL+` UNION ALL `+automation.ScheduledBacklogSQL+workerTotalsSQL, at, automationkit.ExecutorScopes(), tenants, queues)
	} else {
		rows, err = tx.QueryContext(ctx, `WITH inputs AS (SELECT $2::text[] AS tenant_ids, $3::text[] AS names), `+
			workerQueueSQL+workerTotalsSQL, at, tenants, queues)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (telemetry.WorkerBacklogSample, error) {
		var sample telemetry.WorkerBacklogSample
		err := row.Scan(&sample.Queue, &sample.TenantSlot, &sample.State, &sample.Count, &sample.OldestDueAgeSeconds)
		return sample, err
	})
}

const workerQueueSQL = `scheduled(queue,tenant_id,scope_id,job_key,due_at) AS (
		SELECT 'workflow_upgrade',tenant_id,project_id,definition_revision::text,available_at
			FROM project_workflow_upgrade_jobs WHERE state='pending'
		UNION ALL SELECT 'record_node_intent',tenant_id,project_id,id::text,next_attempt_at
			FROM record_node_intents WHERE state='pending' AND next_attempt_at IS NOT NULL
		UNION ALL SELECT 'cross_space_sync',tenant_id,target_project_id,id,next_attempt_at
			FROM cross_space_sync_jobs WHERE status='pending'
		UNION ALL SELECT 'cross_project_node_start',tenant_id,project_id,id::text,ready_at
			FROM cross_project_node_start_jobs
		UNION ALL SELECT 'work_item_type_reuse',tenant_id,target_project_id,
			CASE WHEN isfinite(next_attempt_at) THEN id||':'||((extract(epoch FROM next_attempt_at)*1000000)::bigint)::text END,
			CASE WHEN state IN ('active','blocked') THEN next_attempt_at END
			FROM work_item_type_reuses WHERE next_attempt_at IS NOT NULL
		UNION ALL SELECT 'record_import',tenant_id,project_id,id::text,
			CASE WHEN expires_at>$1::timestamptz THEN greatest(queued_at,available_at) END
			FROM record_import_sessions WHERE queued_at IS NOT NULL AND status IN ('pending','running')
		UNION ALL SELECT 'media_process',tenant_id,project_id,id::text,created_at
			FROM media_runs WHERE state='queued'
		UNION ALL SELECT 'media_cleanup','',NULL,attempt_id,cleanup_after
			FROM media_staging WHERE cleanup_after <= $1::timestamptz
		-- Claims and renewals move the polling hint job_ready_at to the lease end.
		-- Keep the original stage time and let the lease below postpone failed attempts.
		UNION ALL SELECT q.queue,u.tenant_id,u.project_id,u.id::text,
			CASE q.queue WHEN 'file_expire' THEN u.expires_at
				WHEN 'file_gc' THEN u.delete_after
				ELSE u.stage_due_at END
			FROM file_uploads u CROSS JOIN LATERAL (SELECT CASE
				WHEN u.state='discarding' THEN 'file_gc'
				WHEN u.expires_at<=$1::timestamptz THEN 'file_expire'
				WHEN u.state='opening' THEN 'file_open'
				WHEN u.state='sealing' THEN 'file_seal'
				WHEN u.state='verifying' THEN 'file_verify' END AS queue) q
			WHERE u.state NOT IN ('committed','discarded') AND q.queue IS NOT NULL
				AND (q.queue<>'file_gc' OR (u.delete_after<=$1::timestamptz AND u.job_ready_at IS NOT NULL))
		UNION ALL ` + automation.EventBacklogSQL

// An initial claim must not reset the due time. A retry can postpone it.
const workerTotalsSQL = `), deliveries(queue,tenant_id,status,due_at,lease_expires_at) AS (
		SELECT 'webhook_delivery',tenant_id,status,coalesce(next_attempt_at,last_due_at),lease_expires_at
			FROM event_webhook_deliveries WHERE status IN ('pending','retrying','leased')
		UNION ALL SELECT 'notification_channel_delivery',tenant_id,status,coalesce(next_attempt_at,last_due_at),lease_expires_at
			FROM notification_channel_deliveries WHERE status IN ('pending','retrying','leased')
	), entries(queue,tenant_id,outcome,due_at) AS (
		SELECT s.queue,s.tenant_id,'queued',CASE WHEN s.due_at IS NOT NULL AND l.blocked_at IS NULL
			THEN greatest(s.due_at,CASE WHEN l.attempts>0 THEN l.available_at END) END
		FROM scheduled s LEFT JOIN background_job_leases l
			ON (l.queue_kind,l.tenant_id,l.scope_id,l.job_key)=(s.queue,s.tenant_id,s.scope_id,s.job_key)
		UNION ALL SELECT d.queue,d.tenant_id,states.outcome,d.due_at
		FROM deliveries d CROSS JOIN LATERAL (VALUES
			('queued',true),('running',d.lease_expires_at>$1::timestamptz),('retry_pending',d.status='retrying')
		) states(outcome,include) WHERE states.include
		UNION ALL SELECT l.queue_kind,l.tenant_id,states.outcome,l.available_at
		FROM background_job_leases l CROSS JOIN LATERAL (VALUES
			('queued',l.queue_kind='file_reconcile' AND l.blocked_at IS NULL),
			('running',l.leased_until>$1::timestamptz),
			('retry_pending',l.attempts>0 AND l.blocked_at IS NULL AND coalesce(l.leased_until<=$1::timestamptz,true)),
			('dead_letter',l.blocked_at IS NOT NULL)
		) states(outcome,include) WHERE states.include
		UNION ALL SELECT queue_kind,tenant_id,'circuit_open',NULL FROM job_delivery_scopes
			WHERE blocked_until>$1::timestamptz
	), buckets AS (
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
