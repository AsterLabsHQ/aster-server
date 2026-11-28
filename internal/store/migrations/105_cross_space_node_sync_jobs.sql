ALTER TABLE cross_space_sync_jobs
    ADD COLUMN node_sync jsonb,
    ADD CONSTRAINT cross_space_sync_jobs_node_assignment CHECK (
        node_sync IS NULL
        OR (source_event_id IS NOT NULL AND target_event_id IS NULL
            AND workflow_rule_id <> '' AND target_node_id = '' AND target_node_attempt = 0
            AND jsonb_typeof(node_sync) = 'object'
            AND COALESCE(jsonb_typeof(node_sync->'source') = 'object', false)
            AND COALESCE(jsonb_typeof(node_sync->'target') = 'object', false)
            AND COALESCE(node_sync #>> '{source,memberDigest}', '') COLLATE "C" ~ '^[0-9a-f]{64}$'
            AND COALESCE(node_sync #>> '{target,memberDigest}', '') COLLATE "C" ~ '^[0-9a-f]{64}$')
    );

ALTER TABLE audit_events
    DROP CONSTRAINT audit_events_actor_identity,
    ADD CONSTRAINT audit_events_actor_identity CHECK (
        (actor_cross_space_sync_job_id IS NULL AND (
            (actor_member_id IS NOT NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
            OR (actor_member_id IS NULL AND actor_application_id IS NOT NULL AND actor_installation_id IS NOT NULL)
            OR (event_type = 'work_item.node_activated' AND request_id = 'cross-project-node-start'
                AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
        ))
        OR (actor_cross_space_sync_job_id IS NOT NULL
            AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL
            AND actor_automation_run_id IS NULL
            AND (
                (resource_type = 'work_item'
                    AND event_type IN ('work_item.updated', 'work_item.status_changed', 'work_item.node_completed',
                        'work_item.node_activated', 'work_item.node_assignees_changed', 'work_item.roles_changed',
                        'work_item.node_confirmations_revoked')
                    AND (event_type <> 'work_item.node_assignees_changed'
                        OR coalesce(details->>'nodeId', '') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'))
                OR (resource_type = 'work_item_plan' AND event_type = 'work_item.plan_updated')
            ))
    );
