CREATE TABLE cross_project_plan_date_rules (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    target_project_id text NOT NULL,
    target_root_record_id text NOT NULL,
    target_record_id text NOT NULL,
    target_node_id text NOT NULL DEFAULT '',
    source_project_id text NOT NULL,
    source_root_record_id text NOT NULL,
    source_record_id text NOT NULL,
    source_node_id text NOT NULL DEFAULT '',
    source_date text NOT NULL CHECK (source_date IN ('start', 'finish')),
    target_date text NOT NULL CHECK (target_date IN ('start', 'finish')),
    offset_workdays integer NOT NULL CHECK (offset_workdays BETWEEN -366 AND 366),
    target_task_id text GENERATED ALWAYS AS (CASE WHEN target_node_id = '' THEN target_record_id END) STORED,
    source_task_id text GENERATED ALWAYS AS (CASE WHEN source_node_id = '' THEN source_record_id END) STORED,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, target_project_id, target_record_id, target_node_id,
        source_project_id, source_record_id, source_node_id, source_date, target_date),
    FOREIGN KEY (tenant_id, target_project_id, target_root_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, target_project_id, target_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, target_project_id, target_task_id) REFERENCES tasks (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, source_project_id, source_root_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, source_project_id, source_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, source_project_id, source_task_id) REFERENCES tasks (tenant_id, project_id, id),
    CHECK (target_project_id <> source_project_id),
    CHECK (target_node_id = '' OR target_record_id = target_root_record_id),
    CHECK (source_node_id = '' OR source_record_id = source_root_record_id)
);

CREATE INDEX cross_project_plan_date_rules_by_target_root
    ON cross_project_plan_date_rules (tenant_id, target_project_id, target_root_record_id, id);
CREATE INDEX cross_project_plan_date_rules_by_source_root
    ON cross_project_plan_date_rules (tenant_id, source_project_id, source_root_record_id, id);
CREATE INDEX cross_project_plan_date_rules_by_source
    ON cross_project_plan_date_rules (tenant_id, source_project_id, source_record_id, source_node_id);
