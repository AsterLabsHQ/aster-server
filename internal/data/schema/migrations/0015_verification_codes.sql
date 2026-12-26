-- aster:phase=expand
-- Verification code challenges and sealed outbound mail for personal accounts.
CREATE TABLE verification_challenges (
    id uuid PRIMARY KEY,
    purpose text NOT NULL CHECK (purpose IN ('sign_in', 'reset_password', 'add_contact')),
    kind text NOT NULL CHECK (kind IN ('email', 'phone')),
    target text NOT NULL,
    user_id uuid REFERENCES users(id),
    code_mac bytea NOT NULL CHECK (octet_length(code_mac) = 32),
    browser_digest bytea NOT NULL CHECK (octet_length(browser_digest) = 32),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 5),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    CHECK (
        (kind = 'email' AND length(target) <= 254 AND target = lower(target)
            AND target ~ '^[^@[:space:]]+@[^@[:space:]]+$')
        OR (kind = 'phone' AND (target COLLATE "C") ~ '^\+[1-9][0-9]{1,14}$')
    ),
    CHECK (purpose <> 'add_contact' OR user_id IS NOT NULL),
    CHECK (expires_at > created_at),
    CHECK (consumed_at IS NULL OR (consumed_at >= created_at AND consumed_at < expires_at))
);

CREATE INDEX verification_challenges_target_idx ON verification_challenges (kind, target, created_at DESC);
CREATE INDEX verification_challenges_expiry_idx ON verification_challenges (expires_at);

CREATE TABLE identity_messages (
    id uuid PRIMARY KEY,
    target text NOT NULL CHECK (
        length(target) <= 254 AND target = lower(target)
        AND target ~ '^[^@[:space:]]+@[^@[:space:]]+$'
    ),
    template text NOT NULL CHECK (template IN ('verification_code')),
    payload_sealed bytea NOT NULL CHECK (octet_length(payload_sealed) > 0),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    lease_token uuid,
    leased_until timestamptz,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL,
    CHECK ((lease_token IS NULL) = (leased_until IS NULL)),
    CHECK (expires_at > created_at)
);

CREATE INDEX identity_messages_due_idx ON identity_messages (next_attempt_at, id);
CREATE INDEX identity_messages_expiry_idx ON identity_messages (expires_at);

ALTER TABLE account_sessions
    DROP CONSTRAINT account_sessions_method_check,
    ADD CONSTRAINT account_sessions_method_check CHECK (method IN ('password', 'password_setup', 'code'));

ALTER TABLE member_sessions
    DROP CONSTRAINT member_sessions_method_check,
    ADD CONSTRAINT member_sessions_method_check CHECK (method IN ('password', 'password_setup', 'oidc', 'code'));
