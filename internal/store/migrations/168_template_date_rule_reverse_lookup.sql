-- Record deletion checks all three UUID endpoints within the project.
-- The primary key already covers parent_system_id as a leading endpoint.
CREATE INDEX record_plan_template_date_rules_by_source
    ON record_plan_template_date_rules (tenant_id, project_id, source_system_id);
CREATE INDEX record_plan_template_date_rules_by_target
    ON record_plan_template_date_rules (tenant_id, project_id, target_system_id);
