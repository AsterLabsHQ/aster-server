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
            AND event_type IN ('work_item.updated', 'work_item.status_changed', 'work_item.node_completed',
                'work_item.node_activated', 'work_item.node_assignees_changed')
            AND resource_type = 'work_item' AND actor_member_id IS NULL AND actor_application_id IS NULL
            AND actor_installation_id IS NULL AND actor_automation_run_id IS NULL
            AND (event_type <> 'work_item.node_assignees_changed'
                OR coalesce(details->>'nodeId', '') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'))
    );

DROP INDEX audit_events_cross_space_sync_job;

CREATE UNIQUE INDEX audit_events_cross_space_sync_job ON audit_events (tenant_id, actor_cross_space_sync_job_id, event_type)
    WHERE actor_cross_space_sync_job_id IS NOT NULL
        AND event_type NOT IN ('work_item.node_activated', 'work_item.node_assignees_changed');

CREATE UNIQUE INDEX audit_events_cross_space_sync_assignee_refill
    ON audit_events (tenant_id, actor_cross_space_sync_job_id, (details->>'nodeId'))
    WHERE actor_cross_space_sync_job_id IS NOT NULL AND event_type = 'work_item.node_assignees_changed';
