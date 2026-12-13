-- Included by the read-only inventory. A pending clock measures lifecycle
-- age, not time since the last retry. A null clock means it is unavailable.
-- The extra classifications below overlap the lifecycle counts.
WITH jobs (src, tenant_id, bytes, pending, since, delivery_due, extra) AS (
    SELECT 'event_webhook_deliveries', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.created_at, coalesce(t.next_attempt_at, t.last_due_at),
           -- Time window only. Replay still needs a live subscription and authorization.
           CASE WHEN t.status = 'failed' AND t.finished_at BETWEEN
                     :'as_of'::timestamptz - interval '7 days' AND :'as_of'::timestamptz
                THEN 'failed_replay_candidate' END
    FROM :"inventory_schema".event_webhook_deliveries t
    UNION ALL
    SELECT 'notification_channel_deliveries', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.created_at, coalesce(t.next_attempt_at, t.last_due_at), NULL
    FROM :"inventory_schema".notification_channel_deliveries t
    UNION ALL
    SELECT 'automation_runs', t.tenant_id, pg_column_size(t), false, NULL, NULL, NULL
    FROM :"inventory_schema".automation_runs t
    UNION ALL
    SELECT 'automation_collection_batches', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.started_at, NULL, NULL
    FROM :"inventory_schema".automation_collection_batches t
    UNION ALL
    SELECT 'cross_space_sync_jobs', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.created_at, NULL, NULL
    FROM :"inventory_schema".cross_space_sync_jobs t
    UNION ALL
    -- ready_at changes on retry; successful node starts leave no receipt here.
    SELECT 'cross_project_node_start_jobs', t.tenant_id, pg_column_size(t),
           true, NULL, NULL, NULL
    FROM :"inventory_schema".cross_project_node_start_jobs t
    UNION ALL
    SELECT 'project_workflow_upgrade_jobs', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.created_at, NULL, CASE WHEN t.state = 'blocked' THEN 'blocked' END
    FROM :"inventory_schema".project_workflow_upgrade_jobs t
    UNION ALL
    SELECT 'record_node_intents', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.accepted_at, NULL, CASE WHEN t.state = 'blocked' THEN 'blocked' END
    FROM :"inventory_schema".record_node_intents t
    UNION ALL
    -- Preview-only sessions have no job. Keep them separate from the queued backlog.
    SELECT 'record_import_sessions', t.tenant_id, pg_column_size(t),
           CASE WHEN t.status NOT IN ('pending','running') THEN false
                WHEN t.queued_at IS NOT NULL THEN true END, t.queued_at, NULL,
           CASE WHEN t.queued_at IS NULL AND t.status IN ('pending','running') THEN 'unqueued' END
    FROM :"inventory_schema".record_import_sessions t
    UNION ALL
    SELECT 'media_runs', t.tenant_id, pg_column_size(t),
           t.finished_at IS NULL, t.created_at, NULL, NULL
    FROM :"inventory_schema".media_runs t
    UNION ALL
    SELECT 'file_uploads', t.tenant_id, pg_column_size(t),
           t.state NOT IN ('committed', 'discarded'), t.created_at, NULL, NULL
    FROM :"inventory_schema".file_uploads t
    UNION ALL
    SELECT 'agent_runs', t.tenant_id, pg_column_size(t),
           t.ended_at IS NULL, t.created_at, NULL, NULL
    FROM :"inventory_schema".agent_runs t
    UNION ALL
    -- Release ends a lease, but a process that started may still need to stop.
    SELECT 'agent_attempts', t.tenant_id, pg_column_size(t),
           t.released_at IS NULL, t.claimed_at, NULL,
           CASE WHEN t.released_at IS NOT NULL AND t.started_at IS NOT NULL
                     AND t.stopped_at IS NULL THEN 'unconfirmed_stop' END
    FROM :"inventory_schema".agent_attempts t
    UNION ALL
    -- A dead letter is retained separately from unsettled leases. Neither has
    -- a reliable enqueue clock in this table.
    SELECT 'background_job_leases', t.tenant_id, pg_column_size(t),
           CASE WHEN t.blocked_at IS NULL THEN true END, NULL, NULL,
           CASE WHEN t.blocked_at IS NOT NULL THEN 'dead_letter'
                WHEN t.leased_until > :'as_of'::timestamptz THEN 'leased'
                WHEN t.available_at > :'as_of'::timestamptz THEN 'backoff' END
    FROM :"inventory_schema".background_job_leases t
), buckets AS (
    SELECT src, tenant_id, metric, count(*) AS n, sum(bytes) AS size_bytes,
           min(since) FILTER (WHERE isfinite(since) AND since <= :'as_of'::timestamptz) AS oldest,
           min(delivery_due) FILTER (WHERE isfinite(delivery_due)
                                     AND delivery_due <= :'as_of'::timestamptz) AS due
    FROM jobs
    CROSS JOIN LATERAL (VALUES (CASE pending WHEN true THEN 'pending' WHEN false THEN 'terminal' END),
                               (extra)) AS categories(metric)
    WHERE metric IS NOT NULL
    GROUP BY src, tenant_id, metric
)
SELECT jsonb_build_object('kind', 'detail', 'table', src, 'tenant_id', tenant_id,
                          'metric', metric, 'rows', n, 'row_bytes', size_bytes,
                          'oldest_pending_seconds', CASE WHEN metric = 'pending'
                              THEN extract(epoch FROM :'as_of'::timestamptz - oldest) END,
                          'oldest_due_seconds', CASE WHEN metric = 'pending'
                              THEN extract(epoch FROM :'as_of'::timestamptz - due) END)
FROM buckets
ORDER BY src, tenant_id, metric;

-- Count references separately from the distinct revisions they pin. Do not
-- assume that a revoked relation releases a retained historical binding.
WITH bindings AS (
    SELECT b.tenant_id, pg_column_size(b) AS bytes, b.peer_config_revision AS revision,
           CASE b.project_id WHEN r.source_project_id THEN r.target_project_id
                             WHEN r.target_project_id THEN r.source_project_id END AS peer_id
    FROM :"inventory_schema".project_cross_space_field_bindings b
    LEFT JOIN :"inventory_schema".cross_space_relations r
        ON (r.tenant_id, r.id) = (b.tenant_id, b.relation_id)
), protected (src, tenant_id, metric, bytes) AS (
    SELECT 'project_cross_space_field_bindings', tenant_id, 'peer_config_reference', bytes FROM bindings
    UNION ALL
    SELECT 'project_config_revisions', c.tenant_id, 'peer_config_pinned', pg_column_size(c)
    FROM :"inventory_schema".project_config_revisions c
    WHERE EXISTS (
        SELECT 1 FROM bindings b
        WHERE (b.tenant_id, b.peer_id, b.revision) = (c.tenant_id, c.project_id, c.revision)
    )
    UNION ALL
    -- These dedicated receipt tables have no expiry clock. Every retained key counts.
    SELECT 'idempotency_keys', t.tenant_id, 'active_idempotency', pg_column_size(t)
    FROM :"inventory_schema".idempotency_keys t
    UNION ALL
    SELECT 'project_creation_idempotency', t.tenant_id, 'active_idempotency', pg_column_size(t)
    FROM :"inventory_schema".project_creation_idempotency t
    UNION ALL
    SELECT 'agent_receipts', t.tenant_id, 'active_idempotency', pg_column_size(t)
    FROM :"inventory_schema".agent_receipts t
    UNION ALL
    -- Business rows with an embedded key are not additional receipt storage.
    SELECT 'space_access_requests', t.tenant_id, 'embedded_idempotency', pg_column_size(t)
    FROM :"inventory_schema".space_access_requests t
    UNION ALL
    SELECT 'record_import_sessions', t.tenant_id, 'embedded_idempotency', pg_column_size(t)
    FROM :"inventory_schema".record_import_sessions t WHERE t.apply_idempotency_key IS NOT NULL
    UNION ALL
    SELECT 'record_node_intents', t.tenant_id, 'embedded_idempotency', pg_column_size(t)
    FROM :"inventory_schema".record_node_intents t
    UNION ALL
    SELECT 'file_uploads', t.tenant_id, 'embedded_idempotency', pg_column_size(t)
    FROM :"inventory_schema".file_uploads t
    UNION ALL
    SELECT 'work_item_type_reuses', t.tenant_id, 'blocked', pg_column_size(t)
    FROM :"inventory_schema".work_item_type_reuses t WHERE t.state = 'blocked'
    UNION ALL
    SELECT 'job_delivery_scopes', t.tenant_id, 'circuit_open', pg_column_size(t)
    FROM :"inventory_schema".job_delivery_scopes t WHERE t.blocked_until > :'as_of'::timestamptz
)
SELECT jsonb_build_object('kind', 'detail', 'table', src, 'tenant_id', tenant_id,
                          'metric', metric, 'rows', count(*), 'row_bytes', sum(bytes))
FROM protected
GROUP BY src, tenant_id, metric
ORDER BY src, tenant_id, metric;
