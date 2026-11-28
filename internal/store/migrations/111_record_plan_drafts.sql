CREATE TABLE record_plan_drafts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    record_system_id uuid NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    cells jsonb NOT NULL CHECK (jsonb_typeof(cells) = 'array' AND jsonb_array_length(cells) <= 551),
    PRIMARY KEY (tenant_id, project_id, record_system_id),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id) ON DELETE CASCADE
);
