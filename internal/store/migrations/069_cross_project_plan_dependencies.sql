CREATE TABLE cross_project_plan_dependencies (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    target_project_id text NOT NULL,
    target_root_record_id text NOT NULL,
    target_record_id text NOT NULL,
    target_node_id text NOT NULL DEFAULT '',
    predecessor_project_id text NOT NULL,
    predecessor_root_record_id text NOT NULL,
    predecessor_record_id text NOT NULL,
    predecessor_node_id text NOT NULL DEFAULT '',
    kind text NOT NULL,
    target_task_id text GENERATED ALWAYS AS (CASE WHEN target_node_id = '' THEN target_record_id END) STORED,
    predecessor_task_id text GENERATED ALWAYS AS (CASE WHEN predecessor_node_id = '' THEN predecessor_record_id END) STORED,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, target_project_id, target_record_id, target_node_id,
        predecessor_project_id, predecessor_record_id, predecessor_node_id),
    FOREIGN KEY (tenant_id, target_project_id, target_root_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, target_project_id, target_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, target_project_id, target_task_id) REFERENCES tasks (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_root_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_task_id) REFERENCES tasks (tenant_id, project_id, id),
    CHECK (target_project_id <> predecessor_project_id),
    CHECK (target_node_id = '' OR target_record_id = target_root_record_id),
    CHECK (predecessor_node_id = '' OR predecessor_record_id = predecessor_root_record_id),
    CHECK (kind = 'finish_to_finish' OR (kind = 'finish_to_start' AND target_node_id = ''))
);

CREATE INDEX cross_project_plan_dependencies_by_target_root
    ON cross_project_plan_dependencies (tenant_id, target_project_id, target_root_record_id, id);
CREATE INDEX cross_project_plan_dependencies_by_predecessor_root
    ON cross_project_plan_dependencies (tenant_id, predecessor_project_id, predecessor_root_record_id, id);
CREATE INDEX cross_project_plan_dependencies_by_predecessor
    ON cross_project_plan_dependencies (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_node_id);
