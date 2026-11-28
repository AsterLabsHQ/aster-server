CREATE TABLE record_plan_activity_dependencies (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    root_record_id text NOT NULL,
    target_record_id text NOT NULL,
    target_node_id text NOT NULL DEFAULT '',
    predecessor_record_id text NOT NULL,
    predecessor_node_id text NOT NULL DEFAULT '',
    kind text NOT NULL,
    target_task_id text GENERATED ALWAYS AS (CASE WHEN target_node_id = '' THEN target_record_id END) STORED,
    predecessor_task_id text GENERATED ALWAYS AS (CASE WHEN predecessor_node_id = '' THEN predecessor_record_id END) STORED,
    PRIMARY KEY (tenant_id, project_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id),
    FOREIGN KEY (tenant_id, project_id, root_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, target_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, predecessor_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, target_task_id) REFERENCES tasks (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, predecessor_task_id) REFERENCES tasks (tenant_id, project_id, id),
    CHECK (target_node_id <> '' OR predecessor_node_id <> ''),
    CHECK (target_node_id = '' OR target_record_id = root_record_id),
    CHECK (predecessor_node_id = '' OR predecessor_record_id = root_record_id),
    CHECK ((target_record_id, target_node_id) <> (predecessor_record_id, predecessor_node_id)),
    CHECK (kind = 'finish_to_finish' OR (kind = 'finish_to_start' AND target_node_id = '' AND target_record_id <> predecessor_record_id))
);

CREATE INDEX record_plan_activity_dependencies_by_root
    ON record_plan_activity_dependencies (tenant_id, project_id, root_record_id);

CREATE INDEX record_plan_activity_dependencies_by_predecessor
    ON record_plan_activity_dependencies (tenant_id, project_id, predecessor_record_id, predecessor_node_id);
