CREATE INDEX work_time_entries_active_team_summary
    ON work_time_entries (tenant_id, project_id, record_system_id, node_id,
        workflow_config_revision, workflow_type_id, workflow_id, workflow_epoch, work_date)
    INCLUDE (member_id, minutes)
    WHERE voided_at IS NULL;
