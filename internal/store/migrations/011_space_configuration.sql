CREATE TABLE space_config_drafts (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    PRIMARY KEY (tenant_id, space_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id)
);

CREATE TABLE space_config_releases (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    draft_revision bigint NOT NULL CHECK (draft_revision > 0),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    published_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, space_id, revision),
    UNIQUE (tenant_id, space_id, draft_revision),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id)
);

CREATE TABLE space_config_audit_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    release_revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    details jsonb NOT NULL CHECK (jsonb_typeof(details) = 'object'),
    occurred_at timestamptz NOT NULL,
    UNIQUE (tenant_id, space_id, id),
    UNIQUE (tenant_id, space_id, release_revision),
    FOREIGN KEY (tenant_id, space_id, release_revision) REFERENCES space_config_releases (tenant_id, space_id, revision),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE TABLE space_config_outbox (
    position bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id text NOT NULL UNIQUE,
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    event_type text NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version > 0),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    occurred_at timestamptz NOT NULL,
    FOREIGN KEY (tenant_id, space_id, event_id) REFERENCES space_config_audit_events (tenant_id, space_id, id)
);

CREATE INDEX space_config_outbox_by_space ON space_config_outbox (tenant_id, space_id, position);
