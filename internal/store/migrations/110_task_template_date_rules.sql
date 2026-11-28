CREATE TABLE record_plan_template_date_rules (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    parent_id text NOT NULL,
    parent_system_id uuid NOT NULL,
    template_id text NOT NULL,
    source_system_id uuid NOT NULL,
    source_node_id text NOT NULL CHECK (source_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{0,128}$'),
    source_date text NOT NULL CHECK (source_date IN ('start', 'finish')),
    target_system_id uuid NOT NULL,
    target_node_id text NOT NULL CHECK (target_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{0,128}$'),
    target_date text NOT NULL CHECK (target_date IN ('start', 'finish')),
    offset_workdays integer NOT NULL CHECK (offset_workdays BETWEEN -366 AND 366),
    flow_key text,
    flow_config_revision bigint,
    workflow_epoch bigint,
    PRIMARY KEY (tenant_id, project_id, parent_system_id, template_id,
        source_system_id, source_node_id, source_date, target_system_id, target_node_id, target_date),
    FOREIGN KEY (tenant_id, project_id, parent_id, template_id)
        REFERENCES task_template_applications (tenant_id, project_id, parent_id, template_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, parent_id, parent_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    FOREIGN KEY (tenant_id, project_id, source_system_id)
        REFERENCES records (tenant_id, project_id, system_id),
    FOREIGN KEY (tenant_id, project_id, target_system_id)
        REFERENCES records (tenant_id, project_id, system_id),
    CHECK (source_system_id <> target_system_id),
    CHECK ((source_node_id <> '') = (source_system_id = parent_system_id)),
    CHECK ((target_node_id <> '') = (target_system_id = parent_system_id)),
    CHECK (CASE WHEN source_node_id <> '' OR target_node_id <> '' THEN
        flow_key IS NOT NULL AND flow_config_revision IS NOT NULL AND flow_config_revision > 0
            AND workflow_epoch IS NOT NULL AND workflow_epoch >= 0
        ELSE flow_key IS NULL AND flow_config_revision IS NULL AND workflow_epoch IS NULL END)
);
