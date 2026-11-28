ALTER TABLE audit_events ADD COLUMN caused_by_automation_project_id text;

UPDATE audit_events SET caused_by_automation_project_id = project_id
WHERE caused_by_automation_run_id IS NOT NULL;

DO $$
DECLARE prior_fk text;
BEGIN
    SELECT conname INTO STRICT prior_fk FROM pg_constraint
    WHERE conrelid = 'audit_events'::regclass AND contype = 'f'
      AND pg_get_constraintdef(oid) LIKE 'FOREIGN KEY (tenant_id, project_id, caused_by_automation_run_id)%';
    EXECUTE format('ALTER TABLE audit_events DROP CONSTRAINT %I', prior_fk);
END;
$$;

ALTER TABLE audit_events DROP CONSTRAINT audit_events_automation_causation_scope,
    ADD CONSTRAINT audit_events_automation_causation_pair CHECK (
        (caused_by_automation_project_id IS NULL) = (caused_by_automation_run_id IS NULL)
    ),
    ADD CONSTRAINT audit_events_automation_causation_scope CHECK (
        caused_by_automation_run_id IS NULL OR (
            resource_type = 'work_item'
            AND event_type IN ('work_item.node_completed', 'work_item.node_activated', 'work_item.status_changed')
            AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL
            AND actor_automation_run_id IS NULL
            AND (actor_cross_space_sync_job_id IS NOT NULL
                OR request_id = 'plan-deliverable-auto-complete'
                OR (request_id = 'cross-project-node-start' AND event_type = 'work_item.node_activated'))
        )
    ),
    ADD CONSTRAINT audit_events_automation_causation_run_fk
        FOREIGN KEY (tenant_id, caused_by_automation_project_id, caused_by_automation_run_id)
        REFERENCES automation_runs (tenant_id, project_id, id);

CREATE INDEX audit_events_automation_causation_run ON audit_events
    (tenant_id, caused_by_automation_project_id, caused_by_automation_run_id)
    WHERE caused_by_automation_run_id IS NOT NULL;

CREATE INDEX audit_events_node_attempt_origin ON audit_events
    (tenant_id, project_id, resource_id, event_type, (details->>'nodeId'), (details->>'attempt'), resource_revision DESC, id DESC)
    WHERE resource_type = 'work_item' AND event_type IN ('work_item.node_activated', 'work_item.node_completed');
