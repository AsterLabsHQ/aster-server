ALTER TABLE tenant_members ADD COLUMN disabled_at timestamptz;

CREATE TABLE member_oidc_identities (
    issuer text NOT NULL CHECK (octet_length(issuer) BETWEEN 1 AND 2048),
    subject text NOT NULL CHECK (octet_length(subject) BETWEEN 1 AND 255),
    user_id text NOT NULL REFERENCES users (id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (issuer, subject)
);

CREATE TABLE member_login_attempts (
    state_digest bytea PRIMARY KEY CHECK (octet_length(state_digest) = 32),
    browser_digest bytea NOT NULL CHECK (octet_length(browser_digest) = 32),
    tenant_id text NOT NULL REFERENCES tenants (id),
    issuer text NOT NULL CHECK (octet_length(issuer) BETWEEN 1 AND 2048),
    nonce text NOT NULL CHECK (octet_length(nonce) = 43),
    pkce_verifier text NOT NULL CHECK (octet_length(pkce_verifier) = 43),
    expires_at timestamptz NOT NULL
);

CREATE INDEX member_login_attempts_by_expiry ON member_login_attempts (expires_at);

CREATE TABLE member_sessions (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    issuer text NOT NULL,
    subject text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (issuer, subject) REFERENCES member_oidc_identities (issuer, subject) ON DELETE CASCADE
);

CREATE INDEX member_sessions_by_expiry ON member_sessions (expires_at);
CREATE INDEX member_sessions_active_by_member ON member_sessions (tenant_id, member_id) WHERE revoked_at IS NULL;
CREATE INDEX member_sessions_by_binding ON member_sessions (issuer, subject);
