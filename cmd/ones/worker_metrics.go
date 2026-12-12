package main

import (
	"context"
	"database/sql"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/telemetry"
)

func observeWorkerBacklog(ctx context.Context, db *sql.DB) ([]telemetry.WorkerBacklogSample, error) {
	// Queued counts come from concrete queues. Automation evaluates scheduled
	// eligibility from rules and source tables and reports its durable attempts.
	rows, err := db.QueryContext(ctx, `WITH fixed_backlog(queue, count) AS (
		SELECT 'workflow_upgrade', count(*) FROM project_workflow_upgrade_jobs WHERE state='pending'
		UNION ALL SELECT 'record_node_intent',count(*) FROM record_node_intents WHERE state='pending' AND next_attempt_at IS NOT NULL
		UNION ALL SELECT 'cross_space_sync',count(*) FROM cross_space_sync_jobs WHERE status='pending'
		UNION ALL SELECT 'cross_project_node_start',count(*) FROM cross_project_node_start_jobs
		UNION ALL SELECT 'work_item_type_reuse',count(*) FROM work_item_type_reuses WHERE next_attempt_at IS NOT NULL
		UNION ALL SELECT 'record_import',count(*) FROM record_import_sessions WHERE queued_at IS NOT NULL AND status IN ('pending','running')
		UNION ALL SELECT 'webhook_delivery',count(*) FROM event_webhook_deliveries WHERE status IN ('pending','retrying','leased')
		UNION ALL SELECT 'notification_channel_delivery',count(*) FROM notification_channel_deliveries WHERE status IN ('pending','retrying','leased')
		UNION ALL SELECT 'file_open',count(*) FROM file_uploads WHERE state='opening' AND expires_at>statement_timestamp()
		UNION ALL SELECT 'file_seal',count(*) FROM file_uploads WHERE state='sealing' AND expires_at>statement_timestamp()
		UNION ALL SELECT 'file_verify',count(*) FROM file_uploads WHERE state='verifying' AND expires_at>statement_timestamp()
		UNION ALL SELECT 'file_expire',count(*) FROM file_uploads WHERE state NOT IN ('committed','discarded','discarding') AND expires_at<=statement_timestamp()
		UNION ALL SELECT 'file_gc',count(*) FROM file_uploads WHERE state='discarding' AND delete_after<=statement_timestamp() AND job_ready_at IS NOT NULL
	), durable AS (
		SELECT queue_kind, count(*) FILTER (WHERE leased_until>statement_timestamp()) AS running,
			count(*) FILTER (WHERE attempts>0 AND blocked_at IS NULL AND COALESCE(leased_until<=statement_timestamp(),true)) AS retrying,
			count(*) FILTER (WHERE blocked_at IS NOT NULL) AS dead_letters
		FROM background_job_leases GROUP BY queue_kind
	), circuits AS (
		SELECT queue_kind,count(*) AS open FROM job_delivery_scopes
		WHERE blocked_until>statement_timestamp() GROUP BY queue_kind
	)
	SELECT queue,'queued',count FROM fixed_backlog
	UNION ALL SELECT queue_kind,'running',running FROM durable
	UNION ALL SELECT queue_kind,'retry_pending',retrying FROM durable
	UNION ALL SELECT queue_kind,'dead_letter',dead_letters FROM durable
	UNION ALL SELECT queue_kind,'circuit_open',open FROM circuits`)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (telemetry.WorkerBacklogSample, error) {
		var sample telemetry.WorkerBacklogSample
		err := row.Scan(&sample.Queue, &sample.State, &sample.Count)
		return sample, err
	})
}
