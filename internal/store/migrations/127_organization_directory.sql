CREATE TABLE tenant_organization_directories (
    tenant_id text PRIMARY KEY REFERENCES tenants (id),
    revision bigint NOT NULL CHECK (revision > 0)
);

CREATE TABLE tenant_departments (
    tenant_id text NOT NULL REFERENCES tenant_organization_directories (tenant_id),
    id text NOT NULL CHECK (id COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    department_key text NOT NULL CHECK (department_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    name text NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    parent_id text CHECK (parent_id <> id),
    active boolean NOT NULL,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, department_key),
    FOREIGN KEY (tenant_id, parent_id) REFERENCES tenant_departments (tenant_id, id) DEFERRABLE INITIALLY DEFERRED
);

CREATE INDEX tenant_departments_by_parent ON tenant_departments (tenant_id, parent_id, id);
CREATE INDEX tenant_departments_active_by_name ON tenant_departments (tenant_id, name COLLATE "C", department_key COLLATE "C")
    WHERE active;

CREATE TABLE tenant_department_members (
    tenant_id text NOT NULL,
    department_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, department_id, member_id),
    FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX tenant_department_members_by_member ON tenant_department_members (tenant_id, member_id, department_id);

CREATE TABLE tenant_department_ancestors (
    tenant_id text NOT NULL,
    ancestor_id text NOT NULL,
    descendant_id text NOT NULL,
    PRIMARY KEY (tenant_id, ancestor_id, descendant_id),
    FOREIGN KEY (tenant_id, ancestor_id) REFERENCES tenant_departments (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, descendant_id) REFERENCES tenant_departments (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX tenant_department_ancestors_by_descendant ON tenant_department_ancestors (tenant_id, descendant_id, ancestor_id);

CREATE TABLE tenant_organization_directory_events (
    tenant_id text NOT NULL REFERENCES tenant_organization_directories (tenant_id),
    revision bigint NOT NULL CHECK (revision > 0),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'
        AND snapshot->'revision' IS NOT DISTINCT FROM to_jsonb(revision)
        AND jsonb_typeof(snapshot->'departments') IS NOT DISTINCT FROM 'array'),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, revision),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);
