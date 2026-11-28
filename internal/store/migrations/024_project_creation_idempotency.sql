CREATE TABLE project_creation_idempotency (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    key text NOT NULL CHECK (key ~ '^[A-Za-z0-9_.-]{1,128}$'),
    request_hash bytea NOT NULL CHECK (octet_length(request_hash) = 32),
    project_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id, key),
    UNIQUE (tenant_id, project_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);
