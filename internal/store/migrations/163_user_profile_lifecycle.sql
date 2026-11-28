ALTER TABLE users
    ADD COLUMN created_at timestamptz,
    ADD COLUMN updated_at timestamptz,
    ADD COLUMN last_login_at timestamptz,
    ADD COLUMN avatar_url text CHECK (octet_length(avatar_url) BETWEEN 1 AND 2048),
    ADD COLUMN locale text CHECK (octet_length(locale) BETWEEN 1 AND 35),
    ADD COLUMN time_zone text CHECK (octet_length(time_zone) BETWEEN 1 AND 128),
    ADD CONSTRAINT users_timestamp_order CHECK (updated_at >= created_at);

-- Retained sessions prove login, while older account creation and update times are unknown.
UPDATE users account
SET last_login_at = known.last_login_at
FROM (
    SELECT identity.user_id, max(session.created_at) AS last_login_at
    FROM member_sessions session
    JOIN member_oidc_identities identity ON (identity.issuer, identity.subject) = (session.issuer, session.subject)
    JOIN tenant_members member ON (member.tenant_id, member.id, member.user_id) = (session.tenant_id, session.member_id, identity.user_id)
    GROUP BY identity.user_id
) known
WHERE account.id = known.user_id;

ALTER TABLE users
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp();

CREATE FUNCTION set_user_profile_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, OLD.created_at);
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_update_profile_timestamp
BEFORE UPDATE OF name, avatar_url, locale, time_zone ON users FOR EACH ROW
WHEN ((OLD.name, OLD.avatar_url, OLD.locale, OLD.time_zone) IS DISTINCT FROM
      (NEW.name, NEW.avatar_url, NEW.locale, NEW.time_zone))
EXECUTE FUNCTION set_user_profile_updated_at();
