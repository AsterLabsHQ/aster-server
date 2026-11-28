CREATE TABLE tenant_admins (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    granted_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

INSERT INTO tenant_admins (tenant_id, member_id)
SELECT tenant_id, id FROM tenant_members WHERE (tenant_id, id, user_id) IN (
    ('ones-local', 'local-admin', 'ones-local-admin'), ('demo', 'producer', 'demo-producer')
);

CREATE TABLE applications (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id),
    name text NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    visibility text NOT NULL CHECK (visibility IN ('private', 'shared')),
    scopes text[] NOT NULL CHECK (cardinality(scopes) BETWEEN 1 AND 3 AND array_position(scopes, NULL) IS NULL
        AND scopes <@ ARRAY['projects:read', 'work_items:read', 'work_items:write']),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX applications_by_tenant ON applications (tenant_id, created_at, id);

CREATE TABLE application_installations (
    tenant_id text NOT NULL REFERENCES tenants (id),
    id text NOT NULL UNIQUE,
    application_id text NOT NULL REFERENCES applications (id),
    authorized_scopes text[] NOT NULL CHECK (cardinality(authorized_scopes) BETWEEN 1 AND 3
        AND array_position(authorized_scopes, NULL) IS NULL
        AND authorized_scopes <@ ARRAY['projects:read', 'work_items:read', 'work_items:write']),
    credential_revision bigint NOT NULL DEFAULT 1 CHECK (credential_revision > 0),
    secret_digest bytea NOT NULL CHECK (octet_length(secret_digest) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, id, application_id)
);
CREATE UNIQUE INDEX one_active_app_installation_per_tenant ON application_installations (tenant_id, application_id)
    WHERE revoked_at IS NULL;
CREATE INDEX application_installations_by_tenant ON application_installations (tenant_id, created_at, id);

CREATE TABLE application_project_grants (
    tenant_id text NOT NULL,
    installation_id text NOT NULL,
    project_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('editor', 'viewer')),
    PRIMARY KEY (tenant_id, installation_id, project_id),
    FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);

CREATE TABLE application_access_tokens (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    tenant_id text NOT NULL,
    installation_id text NOT NULL,
    credential_revision bigint NOT NULL CHECK (credential_revision > 0),
    scopes text[] NOT NULL CHECK (cardinality(scopes) BETWEEN 1 AND 3 AND array_position(scopes, NULL) IS NULL
        AND scopes <@ ARRAY['projects:read', 'work_items:read', 'work_items:write']),
    expires_at timestamptz NOT NULL,
    FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations (tenant_id, id)
);
CREATE INDEX application_tokens_by_installation ON application_access_tokens (tenant_id, installation_id, expires_at);

CREATE TABLE application_management_audit (
    position bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    application_id text NOT NULL REFERENCES applications (id),
    installation_id text,
    project_id text,
    details jsonb NOT NULL CHECK (jsonb_typeof(details) = 'object'),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, installation_id, application_id) REFERENCES application_installations (tenant_id, id, application_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);
