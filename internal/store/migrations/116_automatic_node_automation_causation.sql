ALTER TABLE audit_events
    ADD COLUMN caused_by_automation_run_id text,
    ADD CONSTRAINT audit_events_automation_causation_scope CHECK (
        caused_by_automation_run_id IS NULL OR (
            request_id = 'plan-deliverable-auto-complete'
            AND resource_type = 'work_item'
            AND event_type IN ('work_item.node_completed', 'work_item.node_activated', 'work_item.status_changed')
            AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL
            AND actor_automation_run_id IS NULL AND actor_cross_space_sync_job_id IS NULL
        )
    ),
    ADD FOREIGN KEY (tenant_id, project_id, caused_by_automation_run_id)
        REFERENCES automation_runs (tenant_id, project_id, id);
