ALTER TABLE applications DROP CONSTRAINT applications_scopes_check,
    ADD CHECK (cardinality(scopes) BETWEEN 1 AND 5 AND array_position(scopes, NULL) IS NULL
        AND scopes <@ ARRAY['projects:read', 'work_items:read', 'work_items:write', 'events:read', 'events:manage']);
ALTER TABLE application_installations DROP CONSTRAINT application_installations_authorized_scopes_check,
    ADD CHECK (cardinality(authorized_scopes) BETWEEN 1 AND 5 AND array_position(authorized_scopes, NULL) IS NULL
        AND authorized_scopes <@ ARRAY['projects:read', 'work_items:read', 'work_items:write', 'events:read', 'events:manage']);
ALTER TABLE application_access_tokens DROP CONSTRAINT application_access_tokens_scopes_check,
    ADD CHECK (cardinality(scopes) BETWEEN 1 AND 5 AND array_position(scopes, NULL) IS NULL
        AND scopes <@ ARRAY['projects:read', 'work_items:read', 'work_items:write', 'events:read', 'events:manage']);

-- An authorization stays stable across role edits. Regranting after deletion has a new epoch.
ALTER TABLE application_project_grants ADD COLUMN authorization_id bigint GENERATED ALWAYS AS IDENTITY;
ALTER TABLE application_project_grants ADD UNIQUE (authorization_id);

CREATE TABLE event_subscriptions (
    tenant_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    installation_id text NOT NULL,
    authorization_id bigint NOT NULL CHECK (authorization_id > 0),
    event_types text[] NOT NULL CHECK (cardinality(event_types) BETWEEN 1 AND 32 AND array_position(event_types, NULL) IS NULL),
    endpoint_url text CHECK (char_length(endpoint_url) BETWEEN 1 AND 2048),
    signing_seed bytea CHECK (octet_length(signing_seed) = 32),
    cursor_key bytea NOT NULL CHECK (octet_length(cursor_key) = 32),
    start_position bigint NOT NULL CHECK (start_position >= 0),
    state text NOT NULL CHECK (state IN ('active', 'pending_verification', 'revoked')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    activated_at timestamptz,
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations (tenant_id, id),
    CHECK ((state = 'revoked') = (revoked_at IS NOT NULL)),
    CHECK (state = 'revoked' OR (endpoint_url IS NULL) = (signing_seed IS NULL)),
    CHECK (state <> 'revoked' OR signing_seed IS NULL),
    CHECK (state <> 'active' OR activated_at IS NOT NULL),
    CHECK (state <> 'pending_verification' OR (activated_at IS NULL AND endpoint_url IS NOT NULL AND start_position = 0))
);

CREATE INDEX event_subscriptions_by_project ON event_subscriptions (tenant_id, project_id, created_at, id);
CREATE INDEX event_subscriptions_by_grant ON event_subscriptions (tenant_id, installation_id, project_id)
    WHERE state <> 'revoked';
