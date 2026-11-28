ALTER TABLE cross_space_sync_jobs
    ALTER COLUMN source_event_id DROP NOT NULL,
    ADD COLUMN target_event_id text,
    ADD CONSTRAINT cross_space_sync_jobs_target_event_fk
        FOREIGN KEY (tenant_id, target_project_id, target_event_id) REFERENCES audit_events (tenant_id, project_id, id),
    ADD CONSTRAINT cross_space_sync_jobs_event_anchor CHECK (
        (source_event_id IS NOT NULL AND target_event_id IS NULL)
        OR (source_event_id IS NULL AND target_event_id IS NOT NULL AND target_node_attempt > 0)
    );

CREATE UNIQUE INDEX cross_space_sync_jobs_target_event_edge_rule_key ON cross_space_sync_jobs
    (tenant_id, target_event_id, edge_id, direction, workflow_rule_id, target_node_id, target_node_attempt)
    WHERE target_event_id IS NOT NULL;
