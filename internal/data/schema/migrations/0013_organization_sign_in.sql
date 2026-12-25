-- aster:phase=expand
-- An organization connects its own OpenID Connect service. A person is known by
-- the connection and the subject, never by an e-mail address.
CREATE TABLE identity_connections (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id uuid NOT NULL,
    name text NOT NULL CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    issuer text NOT NULL CHECK (octet_length(issuer) BETWEEN 9 AND 512 AND issuer LIKE 'https://%'),
    client_id text NOT NULL CHECK (octet_length(client_id) BETWEEN 1 AND 255),
    secret_sealed bytea,
    status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'disabled')),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    tested_revision bigint CHECK (tested_revision <= revision),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (id)
);

CREATE TABLE external_identities (
    tenant_id text NOT NULL,
    connection_id uuid NOT NULL,
    subject text NOT NULL CHECK (octet_length(subject) BETWEEN 1 AND 255),
    member_id text NOT NULL,
    linked_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (connection_id, subject),
    UNIQUE (connection_id, member_id),
    FOREIGN KEY (tenant_id, connection_id) REFERENCES identity_connections(tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);
CREATE INDEX external_identities_by_member ON external_identities (tenant_id, member_id);

-- One redirect to a sign-in service. It is deleted when the person comes back.
CREATE TABLE connection_sign_ins (
    state_digest bytea PRIMARY KEY CHECK (octet_length(state_digest) = 32),
    browser_digest bytea NOT NULL CHECK (octet_length(browser_digest) = 32),
    tenant_id text NOT NULL,
    connection_id uuid NOT NULL,
    connection_revision bigint NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('sign_in', 'link', 'test')),
    member_id text,
    nonce text NOT NULL,
    verifier_sealed bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    CHECK ((purpose = 'sign_in') = (member_id IS NULL)),
    FOREIGN KEY (tenant_id, connection_id) REFERENCES identity_connections(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX connection_sign_ins_expiry ON connection_sign_ins (expires_at);

CREATE TABLE tenant_sign_in_policies (
    tenant_id text PRIMARY KEY REFERENCES tenants(id),
    password_enabled boolean NOT NULL,
    join_mode text NOT NULL CHECK (join_mode IN ('invite_only', 'sso')),
    session_hours integer NOT NULL CHECK (session_hours BETWEEN 1 AND 720),
    revision bigint NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp()
);

CREATE TABLE identity_audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL,
    actor_member_id text,
    action text NOT NULL,
    connection_id uuid,
    details jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object'),
    request_id text NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX identity_audit_events_by_tenant ON identity_audit_events (tenant_id, id);
CREATE INDEX identity_audit_events_by_connection ON identity_audit_events (connection_id, id) WHERE connection_id IS NOT NULL;

ALTER TABLE member_sessions
    ADD COLUMN connection_id uuid,
    DROP CONSTRAINT member_sessions_method_check,
    ADD CONSTRAINT member_sessions_method_check CHECK (method IN ('password', 'password_setup', 'oidc')),
    ADD CONSTRAINT member_sessions_connection_check CHECK ((method = 'oidc') = (connection_id IS NOT NULL));
CREATE INDEX member_sessions_by_connection ON member_sessions (connection_id)
    WHERE connection_id IS NOT NULL AND revoked_at IS NULL;

-- The first sign-in through a service creates an account for the organization
-- without an acting member.
ALTER TABLE user_account_audit_events
    DROP CONSTRAINT user_account_audit_actor,
    ADD CONSTRAINT user_account_audit_actor CHECK ((actor_member_id IS NULL OR actor_tenant_id IS NOT NULL)
        AND (actor_user_id IS NULL OR actor_member_id IS NOT NULL));

ALTER TABLE users
    DROP CONSTRAINT users_creation_provenance,
    ADD CONSTRAINT users_creation_provenance CHECK (
        (creation_source = 'tenant_admin' AND created_by_tenant_id IS NOT NULL AND created_by_member_id IS NOT NULL)
        OR (creation_source = 'sso' AND created_by_user_id IS NULL AND created_by_tenant_id IS NOT NULL AND created_by_member_id IS NULL)
        OR (creation_source IN ('operator', 'database') AND created_by_user_id IS NULL AND created_by_tenant_id IS NULL AND created_by_member_id IS NULL));
