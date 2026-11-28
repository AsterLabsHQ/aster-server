ALTER TABLE work_time_entries
    ADD COLUMN node_attempt integer,
    ADD CONSTRAINT work_time_entry_node_attempt_check
        CHECK (node_attempt IS NULL OR (node_id <> '' AND node_attempt > 0));

CREATE INDEX work_time_entries_current_node_attempt
    ON work_time_entries (tenant_id, project_id, record_system_id, node_id,
        workflow_config_revision, workflow_type_id, workflow_id, workflow_epoch, node_attempt)
    WHERE voided_at IS NULL AND node_attempt IS NOT NULL;
