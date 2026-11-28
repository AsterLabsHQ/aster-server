CREATE TABLE tenants (
    id text PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE users (
    id text PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE tenant_members (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id text NOT NULL,
    user_id text NOT NULL REFERENCES users (id),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, user_id)
);

CREATE TABLE projects (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id text NOT NULL,
    name text NOT NULL,
    current_config_revision bigint CHECK (current_config_revision > 0),
    PRIMARY KEY (tenant_id, id)
);

CREATE TABLE project_config_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    published_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);

ALTER TABLE projects ADD FOREIGN KEY (tenant_id, id, current_config_revision)
    REFERENCES project_config_revisions (tenant_id, project_id, revision);

CREATE TABLE project_members (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('admin', 'editor', 'viewer')),
    PRIMARY KEY (tenant_id, project_id, member_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE TABLE entity_types (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    key text NOT NULL,
    name text NOT NULL,
    is_task boolean NOT NULL DEFAULT false,
    position integer NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, key),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);

CREATE TABLE field_defs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    id text NOT NULL,
    key text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('text', 'number', 'select', 'boolean')),
    position integer NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, project_id, type_id, id),
    UNIQUE (tenant_id, project_id, type_id, key),
    FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types (tenant_id, project_id, id)
);

CREATE TABLE field_options (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    field_id text NOT NULL,
    id text NOT NULL,
    label text NOT NULL,
    position integer NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, project_id, type_id, field_id, id),
    FOREIGN KEY (tenant_id, project_id, type_id, field_id)
        REFERENCES field_defs (tenant_id, project_id, type_id, id)
);

CREATE TABLE module_defs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    type_id text NOT NULL,
    name text NOT NULL,
    position integer NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types (tenant_id, project_id, id)
);

CREATE TABLE records (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    type_id text NOT NULL,
    title text NOT NULL CHECK (length(btrim(title)) BETWEEN 1 AND 200),
    status text NOT NULL DEFAULT 'todo' CHECK (status IN ('todo', 'in_progress', 'done')),
    attributes jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(attributes) = 'object'),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    config_revision bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    archived_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, type_id, id),
    FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision)
);

CREATE INDEX records_by_type ON records (tenant_id, project_id, type_id, created_at, id)
    WHERE archived_at IS NULL;

CREATE TABLE tasks (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    owner_id text NOT NULL CHECK (owner_id <> id),
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, owner_id) REFERENCES records (tenant_id, project_id, id)
);

CREATE INDEX tasks_by_owner ON tasks (tenant_id, project_id, owner_id, id);

CREATE TABLE task_assignees (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    task_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, task_id, member_id),
    FOREIGN KEY (tenant_id, project_id, task_id) REFERENCES tasks (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, member_id)
        REFERENCES project_members (tenant_id, project_id, member_id)
);

CREATE INDEX task_assignees_by_member ON task_assignees (tenant_id, project_id, member_id, task_id);

CREATE TABLE relation_defs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    reverse_name text NOT NULL,
    source_type_id text NOT NULL,
    target_type_id text NOT NULL,
    target_field_id text,
    target_option_id text,
    source_max integer CHECK (source_max > 0),
    target_max integer CHECK (target_max > 0),
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, id, source_type_id, target_type_id),
    CHECK ((target_field_id IS NULL) = (target_option_id IS NULL)),
    FOREIGN KEY (tenant_id, project_id, source_type_id) REFERENCES entity_types (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, target_type_id) REFERENCES entity_types (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, target_type_id, target_field_id, target_option_id)
        REFERENCES field_options (tenant_id, project_id, type_id, field_id, id)
);

CREATE TABLE record_links (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    relation_id text NOT NULL,
    source_type_id text NOT NULL,
    target_type_id text NOT NULL,
    source_id text NOT NULL,
    target_id text NOT NULL CHECK (source_id <> target_id),
    PRIMARY KEY (tenant_id, project_id, relation_id, source_id, target_id),
    FOREIGN KEY (tenant_id, project_id, relation_id, source_type_id, target_type_id)
        REFERENCES relation_defs (tenant_id, project_id, id, source_type_id, target_type_id),
    FOREIGN KEY (tenant_id, project_id, source_type_id, source_id)
        REFERENCES records (tenant_id, project_id, type_id, id),
    FOREIGN KEY (tenant_id, project_id, target_type_id, target_id)
        REFERENCES records (tenant_id, project_id, type_id, id)
);

CREATE INDEX record_links_reverse ON record_links (tenant_id, project_id, relation_id, target_id, source_id);

CREATE TABLE audit_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    resource_type text NOT NULL,
    resource_id text NOT NULL,
    resource_revision bigint CHECK (resource_revision > 0),
    details jsonb NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX audit_events_by_resource ON audit_events
    (tenant_id, project_id, resource_type, resource_id, occurred_at);

CREATE TABLE event_outbox (
    position bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id text NOT NULL UNIQUE,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    event_type text NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version > 0),
    payload jsonb NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, project_id, event_id) REFERENCES audit_events (tenant_id, project_id, id)
);

CREATE INDEX event_outbox_by_project ON event_outbox (tenant_id, project_id, position);

CREATE TABLE idempotency_keys (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    member_id text NOT NULL,
    operation text NOT NULL,
    key text NOT NULL CHECK (length(key) BETWEEN 1 AND 128),
    request_hash bytea NOT NULL,
    response jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, member_id, operation, key),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);
