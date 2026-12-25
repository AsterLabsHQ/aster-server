-- aster:phase=expand
-- Enforced organization SSO, verified domains, emergency owners, and token limits.
ALTER TABLE tenant_sign_in_policies
    ADD COLUMN sso_required boolean NOT NULL DEFAULT false,
    ADD COLUMN token_max_days integer CHECK (token_max_days BETWEEN 1 AND 365);

CREATE TABLE tenant_emergency_accounts (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, member_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE tenant_domains (
    tenant_id text NOT NULL REFERENCES tenants(id),
    domain text NOT NULL CHECK (
        octet_length(domain) BETWEEN 3 AND 253
        AND domain = lower(domain)
        AND (domain COLLATE "C") ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$'
    ),
    challenge text NOT NULL CHECK (octet_length(challenge) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    verified_at timestamptz,
    last_checked_at timestamptz,
    PRIMARY KEY (tenant_id, domain)
);

CREATE UNIQUE INDEX tenant_domains_verified_unique
    ON tenant_domains (domain)
    WHERE verified_at IS NOT NULL;

ALTER TABLE external_identities
    ADD COLUMN last_login_at timestamptz;

ALTER TABLE sign_in_tickets
    ADD COLUMN emergency boolean NOT NULL DEFAULT false;

ALTER TABLE member_sessions
    DROP CONSTRAINT member_sessions_method_check,
    ADD CONSTRAINT member_sessions_method_check
        CHECK (method IN ('password', 'password_setup', 'oidc', 'code', 'emergency'));

ALTER TABLE verification_challenges
    DROP CONSTRAINT verification_challenges_purpose_check,
    ADD CONSTRAINT verification_challenges_purpose_check
        CHECK (purpose IN ('sign_in', 'reset_password', 'add_contact', 'register', 'emergency'));

ALTER TABLE identity_messages
    DROP CONSTRAINT identity_messages_template_check,
    ADD CONSTRAINT identity_messages_template_check
        CHECK (template IN ('verification_code', 'invitation', 'emergency_access'));
