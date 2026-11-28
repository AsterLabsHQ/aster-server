ALTER TABLE cross_project_plan_dependencies
    ADD COLUMN schedule_linked boolean NOT NULL DEFAULT false;

CREATE INDEX cross_project_plan_schedule_links_by_target
    ON cross_project_plan_dependencies (tenant_id, target_project_id, target_record_id, target_node_id)
    WHERE schedule_linked;

CREATE INDEX cross_project_plan_schedule_links_by_predecessor
    ON cross_project_plan_dependencies (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_node_id)
    WHERE schedule_linked;
