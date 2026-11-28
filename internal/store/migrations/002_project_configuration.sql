ALTER TABLE entity_types ADD COLUMN workflow jsonb
    CHECK (workflow IS NULL OR jsonb_typeof(workflow) = 'object');

ALTER TABLE field_defs ADD COLUMN required boolean NOT NULL DEFAULT false;

ALTER TABLE records DROP CONSTRAINT records_status_check;
ALTER TABLE records ADD CONSTRAINT records_status_check CHECK (status ~ '^[A-Za-z0-9_.-]{1,128}$');

CREATE TABLE project_templates (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id text NOT NULL,
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    description text NOT NULL DEFAULT '' CHECK (length(description) <= 500),
    created_by text NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, created_by) REFERENCES tenant_members (tenant_id, id)
);
