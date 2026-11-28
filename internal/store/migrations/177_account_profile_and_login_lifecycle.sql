DROP TRIGGER users_update_profile_timestamp ON users;

ALTER TABLE users RENAME COLUMN name TO display_name;
ALTER TABLE users
    ADD COLUMN given_name text CHECK (char_length(given_name) BETWEEN 1 AND 120 AND given_name = btrim(given_name)),
    ADD COLUMN family_name text CHECK (char_length(family_name) BETWEEN 1 AND 120 AND family_name = btrim(family_name)),
    ADD COLUMN status text NOT NULL DEFAULT 'active',
    ADD COLUMN revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    ADD COLUMN suspended_at timestamptz,
    ADD COLUMN closed_at timestamptz,
    ADD CONSTRAINT users_display_name_valid CHECK (char_length(display_name) BETWEEN 1 AND 120 AND display_name = btrim(display_name)),
    ADD CONSTRAINT users_status_timestamps CHECK (
        (status = 'active' AND suspended_at IS NULL AND closed_at IS NULL)
        OR (status = 'suspended' AND suspended_at IS NOT NULL AND closed_at IS NULL
            AND (created_at IS NULL OR suspended_at >= created_at))
        OR (status = 'closed' AND suspended_at IS NULL AND closed_at IS NOT NULL
            AND (created_at IS NULL OR closed_at >= created_at))
    );

CREATE OR REPLACE FUNCTION set_user_profile_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status = 'closed' AND (NEW.status, NEW.closed_at) IS DISTINCT FROM (OLD.status, OLD.closed_at) THEN
        RAISE EXCEPTION 'a closed account cannot be reopened' USING ERRCODE = '23514';
    END IF;

    IF (NEW.display_name, NEW.given_name, NEW.family_name, NEW.avatar_url, NEW.locale, NEW.time_zone,
            NEW.status, NEW.suspended_at, NEW.closed_at)
        IS DISTINCT FROM (OLD.display_name, OLD.given_name, OLD.family_name, OLD.avatar_url, OLD.locale,
            OLD.time_zone, OLD.status, OLD.suspended_at, OLD.closed_at) THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, OLD.created_at, NEW.suspended_at, NEW.closed_at);
        NEW.revision := OLD.revision + 1;
    ELSE
        NEW.updated_at := OLD.updated_at;
        NEW.revision := OLD.revision;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_update_profile_timestamp
BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION set_user_profile_updated_at();

ALTER TABLE member_oidc_identities
    ADD COLUMN updated_at timestamptz,
    ADD COLUMN last_used_at timestamptz,
    ADD COLUMN revoked_at timestamptz;

UPDATE member_oidc_identities identity
SET updated_at = identity.created_at,
    last_used_at = (SELECT max(session.created_at) FROM member_sessions session
        JOIN tenant_members member ON (member.tenant_id, member.id, member.user_id)
            = (session.tenant_id, session.member_id, identity.user_id)
        WHERE (session.issuer, session.subject) = (identity.issuer, identity.subject));

ALTER TABLE member_oidc_identities
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET NOT NULL,
    ADD CONSTRAINT member_oidc_identity_time_order CHECK (updated_at >= created_at
        AND (last_used_at IS NULL OR last_used_at >= created_at)
        AND (revoked_at IS NULL OR (revoked_at >= created_at AND (last_used_at IS NULL OR revoked_at >= last_used_at))));

CREATE INDEX member_oidc_identities_by_user ON member_oidc_identities (user_id);

CREATE FUNCTION touch_member_oidc_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.issuer, NEW.subject, NEW.user_id) IS DISTINCT FROM (OLD.issuer, OLD.subject, OLD.user_id) THEN
        RAISE EXCEPTION 'the owner of a login identity is immutable' USING ERRCODE = '23514';
    END IF;
    IF NEW.revoked_at IS DISTINCT FROM OLD.revoked_at THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.revoked_at);
    ELSE
        NEW.updated_at := OLD.updated_at;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER member_oidc_identities_touch
BEFORE UPDATE ON member_oidc_identities FOR EACH ROW EXECUTE FUNCTION touch_member_oidc_identity();

CREATE FUNCTION revoke_sessions_for_disabled_account() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE member_sessions session SET revoked_at = GREATEST(statement_timestamp(), session.created_at)
    FROM member_oidc_identities identity
    WHERE identity.user_id = NEW.id AND (session.issuer, session.subject) = (identity.issuer, identity.subject)
        AND session.revoked_at IS NULL;
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_revoke_sessions_on_disable
AFTER UPDATE OF status ON users FOR EACH ROW WHEN (OLD.status = 'active' AND NEW.status <> 'active')
EXECUTE FUNCTION revoke_sessions_for_disabled_account();

CREATE FUNCTION revoke_sessions_for_disabled_oidc_binding() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE member_sessions session SET revoked_at = GREATEST(statement_timestamp(), session.created_at)
    WHERE (session.issuer, session.subject) = (NEW.issuer, NEW.subject) AND session.revoked_at IS NULL;
    RETURN NEW;
END;
$$;

CREATE TRIGGER member_oidc_identities_revoke_sessions
AFTER UPDATE OF revoked_at ON member_oidc_identities FOR EACH ROW
WHEN (OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL) EXECUTE FUNCTION revoke_sessions_for_disabled_oidc_binding();

CREATE TABLE user_contacts (
    id uuid PRIMARY KEY CHECK (id::text ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
    user_id uuid NOT NULL REFERENCES users (id),
    kind text NOT NULL CHECK (kind IN ('email', 'phone')),
    value text NOT NULL CHECK (char_length(value) BETWEEN 1 AND 254 AND value = btrim(value)),
    normalized_value text NOT NULL CHECK (char_length(normalized_value) BETWEEN 1 AND 254
        AND normalized_value = btrim(normalized_value)),
    is_primary boolean NOT NULL DEFAULT false,
    verified_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    UNIQUE (user_id, kind, normalized_value),
    CHECK (updated_at >= created_at AND (verified_at IS NULL OR verified_at >= created_at))
);

CREATE UNIQUE INDEX user_contacts_one_primary ON user_contacts (user_id, kind) WHERE is_primary;

CREATE FUNCTION touch_user_contact() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.kind, NEW.value, NEW.normalized_value, NEW.user_id)
        IS DISTINCT FROM (OLD.kind, OLD.value, OLD.normalized_value, OLD.user_id) THEN
        NEW.verified_at := NULL;
    END IF;
    IF (NEW.user_id, NEW.kind, NEW.value, NEW.normalized_value, NEW.is_primary, NEW.verified_at)
        IS DISTINCT FROM (OLD.user_id, OLD.kind, OLD.value, OLD.normalized_value, OLD.is_primary, OLD.verified_at) THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at);
    ELSE
        NEW.updated_at := OLD.updated_at;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER user_contacts_touch
BEFORE UPDATE ON user_contacts FOR EACH ROW EXECUTE FUNCTION touch_user_contact();
