CREATE TABLE tenant_permission_groups (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id text NOT NULL,
    name text NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    active boolean NOT NULL DEFAULT true,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT tenant_permission_group_name_unique UNIQUE (tenant_id, name)
);

CREATE TABLE tenant_permission_group_members (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, group_id, member_id),
    FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups (tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE TABLE tenant_permission_group_events (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    after_state jsonb NOT NULL CHECK (jsonb_typeof(after_state) = 'object'),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, group_id, revision),
    FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups (tenant_id, id),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id),
    CHECK ((revision = 1 AND event_type = 'tenant.permission_group_created')
        OR (revision > 1 AND event_type = 'tenant.permission_group_updated'))
);
