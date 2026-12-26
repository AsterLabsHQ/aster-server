-- aster:phase=expand
-- Organization invitations for personal accounts and the jobs that grant their roles.
CREATE TABLE tenant_invitations (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id uuid NOT NULL,
    target text NOT NULL CHECK (
        length(target) <= 254 AND target = lower(target)
        AND target ~ '^[^@[:space:]]+@[^@[:space:]]+$'
    ),
    role_grants jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(role_grants) = 'array'),
    invited_by_member_id text NOT NULL,
    digest bytea NOT NULL UNIQUE CHECK (octet_length(digest) = 32),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz,
    accepted_member_id text,
    declined_at timestamptz,
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (id),
    FOREIGN KEY (tenant_id, invited_by_member_id) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, accepted_member_id) REFERENCES tenant_members(tenant_id, id),
    CHECK (expires_at > created_at),
    CHECK ((accepted_at IS NULL) = (accepted_member_id IS NULL)),
    CHECK (num_nonnulls(accepted_at, declined_at, revoked_at) <= 1),
    CHECK (accepted_at IS NULL OR (accepted_at >= created_at AND accepted_at < expires_at)),
    CHECK (declined_at IS NULL OR (declined_at >= created_at AND declined_at < expires_at)),
    CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

CREATE UNIQUE INDEX tenant_invitations_open_target_unique
    ON tenant_invitations (tenant_id, target)
    WHERE accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL;

CREATE INDEX tenant_invitations_by_tenant_created
    ON tenant_invitations (tenant_id, created_at DESC, id DESC);

CREATE INDEX tenant_invitations_open_by_target
    ON tenant_invitations (target, expires_at)
    WHERE accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL;

CREATE INDEX tenant_invitations_expiry_idx
    ON tenant_invitations (expires_at);

CREATE TABLE invitation_role_jobs (
    tenant_id text NOT NULL,
    invitation_id uuid NOT NULL,
    inviter_member_id text NOT NULL,
    member_id text NOT NULL,
    role_grants jsonb NOT NULL CHECK (jsonb_typeof(role_grants) = 'array'),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    applied_at timestamptz,
    refused jsonb CHECK (jsonb_typeof(refused) = 'array'),
    PRIMARY KEY (tenant_id, invitation_id),
    CHECK ((applied_at IS NULL) = (refused IS NULL))
);

CREATE INDEX invitation_role_jobs_pending
    ON invitation_role_jobs (created_at, tenant_id, invitation_id)
    WHERE applied_at IS NULL;

ALTER TABLE identity_messages
    DROP CONSTRAINT identity_messages_template_check,
    ADD CONSTRAINT identity_messages_template_check CHECK (template IN ('verification_code', 'invitation'));

-- The daily limit of invitation mails counts these events.
CREATE INDEX identity_audit_events_invitation_mails
    ON identity_audit_events (tenant_id, occurred_at)
    WHERE action IN ('invitation_created', 'invitation_resent');
