CREATE TABLE work_time_entries (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_system_id uuid NOT NULL,
    id uuid NOT NULL,
    member_id text NOT NULL,
    node_id text NOT NULL DEFAULT '',
    workflow_type_id text NOT NULL DEFAULT '',
    workflow_id text NOT NULL DEFAULT '',
    workflow_config_revision bigint,
    workflow_epoch bigint NOT NULL DEFAULT 0 CHECK (workflow_epoch >= 0),
    work_date date NOT NULL CHECK (work_date BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'),
    minutes integer NOT NULL CHECK (minutes BETWEEN 1 AND 1440),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 2000),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    voided_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id, record_system_id) REFERENCES records (tenant_id, project_id, system_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id, workflow_config_revision, workflow_type_id, workflow_id)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT work_time_entry_node_pin CHECK (
        (node_id = '' AND workflow_type_id = '' AND workflow_id = '' AND workflow_config_revision IS NULL AND workflow_epoch = 0)
        OR (
            node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND workflow_type_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND workflow_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND workflow_config_revision IS NOT NULL AND workflow_config_revision > 0
        )
    )
);

CREATE INDEX work_time_entries_active_author_record
    ON work_time_entries (tenant_id, project_id, record_system_id, member_id, work_date DESC, id DESC)
    WHERE voided_at IS NULL;
