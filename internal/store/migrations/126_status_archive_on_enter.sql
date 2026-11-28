ALTER TABLE audit_events
    DROP CONSTRAINT audit_events_actor_identity,
    ADD CONSTRAINT audit_events_actor_identity CHECK (
        (actor_cross_space_sync_job_id IS NULL AND (
            (actor_member_id IS NOT NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
            OR (actor_member_id IS NULL AND actor_application_id IS NOT NULL AND actor_installation_id IS NOT NULL)
            OR (event_type = 'work_item.node_activated' AND request_id = 'cross-project-node-start'
                AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
            OR (request_id = 'plan-deliverable-auto-complete' AND resource_type = 'work_item'
                AND event_type IN ('work_item.node_completed', 'work_item.node_activated', 'work_item.status_changed')
                AND (event_type <> 'work_item.node_completed' OR coalesce(details->>'completionTrigger', '') = 'deliverables')
                AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL
                AND actor_automation_run_id IS NULL)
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
                OR (resource_type = 'work_item' AND event_type = 'work_item.archived'
                    AND request_id = actor_cross_space_sync_job_id AND resource_revision IS NOT NULL AND resource_revision > 0
                    AND COALESCE(jsonb_typeof(details->'archivedAt'), '') = 'string'
                    AND details = jsonb_build_object('archivedAt', details->'archivedAt'))
                OR (resource_type = 'work_item_plan' AND event_type = 'work_item.plan_updated')
            ))
    ),
    DROP CONSTRAINT audit_events_automation_causation_scope,
    ADD CONSTRAINT audit_events_automation_causation_scope CHECK (
        caused_by_automation_run_id IS NULL OR (
            resource_type = 'work_item'
            AND (event_type IN ('work_item.node_completed', 'work_item.node_activated', 'work_item.status_changed')
                OR (event_type = 'work_item.archived' AND actor_cross_space_sync_job_id IS NOT NULL))
            AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL
            AND actor_automation_run_id IS NULL
            AND (actor_cross_space_sync_job_id IS NOT NULL
                OR request_id = 'plan-deliverable-auto-complete'
                OR (request_id = 'cross-project-node-start' AND event_type = 'work_item.node_activated'))
        )
    );
