-- No archive receipts or investigation holds are available in this schema.
-- Every audit older than 90 days needs verification, including those older
-- than 365 days. These are overlapping counts, never disposal approvals.
WITH audits (relation_name, tenant_id, occurred_at, row_bytes, replay_hold) AS (
    SELECT 'audit_events', a.tenant_id, a.occurred_at, pg_column_size(a),
        CASE WHEN a.event_type = 'task_template.applied'
                  AND a.resource_type = 'task_template_application'
             THEN EXISTS (
                 SELECT 1 FROM :"inventory_schema".task_template_applications r
                 WHERE (r.tenant_id, r.project_id, r.id) = (a.tenant_id, a.project_id, a.resource_id)
             ) ELSE false END
    FROM :"inventory_schema".audit_events a
    UNION ALL
    SELECT 'space_audit_events', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".space_audit_events a
    UNION ALL
    SELECT 'application_management_audit', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".application_management_audit a
    UNION ALL
    SELECT 'project_template_lifecycle_audit', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".project_template_lifecycle_audit a
    UNION ALL
    SELECT 'tenant_member_audit_events', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".tenant_member_audit_events a
    UNION ALL
    SELECT 'tenant_organization_directory_events', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".tenant_organization_directory_events a
    UNION ALL
    SELECT 'tenant_permission_group_events', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".tenant_permission_group_events a
    UNION ALL
    SELECT 'tenant_planning_team_events', tenant_id, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".tenant_planning_team_events a
    UNION ALL
    SELECT 'agent_audits', tenant_id, created_at, pg_column_size(a), false
    FROM :"inventory_schema".agent_audits a
    UNION ALL
    -- Account history is global even if an actor happened to belong to a tenant.
    SELECT 'account_credential_audit_events', NULL, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".account_credential_audit_events a
    UNION ALL
    SELECT 'user_account_audit_events', NULL, occurred_at, pg_column_size(a), false
    FROM :"inventory_schema".user_account_audit_events a
)
SELECT jsonb_build_object('kind', 'detail', 'table', relation_name, 'tenant_id', tenant_id,
                          'metric', metric, 'rows', count(*), 'row_bytes', sum(row_bytes))
FROM audits
CROSS JOIN LATERAL (VALUES
    ('archive_unverified_90d', true),
    ('past_365d', occurred_at < :'as_of'::timestamptz - interval '365 days'),
    ('template_replay_hold_90d', replay_hold)
) m(metric, included)
WHERE occurred_at < :'as_of'::timestamptz - interval '90 days' AND included
GROUP BY relation_name, tenant_id, metric
ORDER BY relation_name, tenant_id, metric;

-- Log positions share the history window of the events they order.
-- A published message can count both as terminal and as held.
WITH events (relation_name, tenant_id, row_bytes, occurred_at, published_at, blocked_at) AS (
    SELECT 'event_outbox', tenant_id, pg_column_size(o), occurred_at, NULL::timestamptz, NULL::timestamptz
    FROM :"inventory_schema".event_outbox o
    WHERE occurred_at < :'as_of'::timestamptz - interval '30 days'
    UNION ALL
    SELECT 'space_event_outbox', tenant_id, pg_column_size(o), occurred_at, NULL, NULL
    FROM :"inventory_schema".space_event_outbox o
    WHERE occurred_at < :'as_of'::timestamptz - interval '30 days'
    UNION ALL
    SELECT 'event_log_positions', tenant_id, pg_column_size(p), occurred_at, NULL, NULL
    FROM :"inventory_schema".event_log_positions p
    WHERE occurred_at < :'as_of'::timestamptz - interval '30 days'
    UNION ALL
    SELECT 'message_outbox', tenant_id, pg_column_size(o), created_at, NULL, NULL
    FROM :"inventory_schema".message_outbox o
    WHERE created_at < :'as_of'::timestamptz - interval '30 days'
    UNION ALL
    SELECT 'message_relay_queue', tenant_id, pg_column_size(q), created_at, published_at, blocked_at
    FROM :"inventory_schema".message_relay_queue q
)
SELECT jsonb_build_object('kind', 'detail', 'table', relation_name, 'tenant_id', tenant_id,
                          'metric', metric, 'rows', count(*), 'row_bytes', sum(row_bytes),
                          'oldest_pending_seconds', CASE WHEN metric = 'pending' THEN
                              extract(epoch FROM :'as_of'::timestamptz -
                                  (min(occurred_at) FILTER (WHERE isfinite(occurred_at)
                                      AND occurred_at <= :'as_of'::timestamptz)))
                          END)
FROM events
CROSS JOIN LATERAL (VALUES
    ('past_30d_held', relation_name <> 'message_relay_queue'
                      OR published_at < :'as_of'::timestamptz - interval '30 days'),
    ('terminal', published_at IS NOT NULL),
    ('pending', relation_name = 'message_relay_queue' AND published_at IS NULL),
    ('blocked', blocked_at IS NOT NULL)
) m(metric, included)
WHERE included
GROUP BY relation_name, tenant_id, metric
ORDER BY relation_name, tenant_id, metric;

-- Mutually exclusive notification buckets. A node action seed indicates
-- potential eligibility only. Do not mint actions or infer current access.
WITH receipts AS (
    SELECT n.tenant_id, pg_column_size(n) AS row_bytes,
        CASE
            WHEN n.read_at IS NULL THEN 'unread_held'
            WHEN greatest(n.latest_at, n.read_at) >= :'as_of'::timestamptz - interval '90 days'
                THEN 'read_within_90d'
            WHEN n.action_seed IS NOT NULL OR n.kind = 'review_issue'
                OR (n.kind = 'space_access_review' AND coalesce(r.status, 'pending') = 'pending')
                THEN 'read_past_90d_action_hold'
            ELSE 'read_past_90d_review'
        END AS metric
    FROM :"inventory_schema".member_notifications n
    LEFT JOIN :"inventory_schema".member_space_access_notifications d
        ON n.kind = 'space_access_review' AND (d.tenant_id, d.notification_id) = (n.tenant_id, n.id)
    LEFT JOIN :"inventory_schema".space_access_requests r
        ON (r.tenant_id, r.space_id, r.id) = (d.tenant_id, d.space_id, d.request_id)
)
SELECT jsonb_build_object('kind', 'detail', 'table', 'member_notifications', 'tenant_id', tenant_id,
                          'metric', metric, 'rows', count(*), 'row_bytes', sum(row_bytes))
FROM receipts
GROUP BY tenant_id, metric
ORDER BY tenant_id, metric;
