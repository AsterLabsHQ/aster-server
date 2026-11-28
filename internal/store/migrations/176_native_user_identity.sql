LOCK TABLE users, tenant_members, member_oidc_identities IN ACCESS EXCLUSIVE MODE;

-- Account identifiers are internal. Preserve existing UUIDs and use the same
-- stable mapping in all three columns for accounts created before UUID issuance.
CREATE FUNCTION pg_temp.native_user_id(legacy_id text) RETURNS uuid
LANGUAGE sql IMMUTABLE STRICT SET search_path = pg_catalog AS $$
    SELECT CASE legacy_id
        WHEN 'demo-producer' THEN '019b76da-a801-7a87-858d-5ed207400001'::uuid
        WHEN 'demo-zhou' THEN '019b76da-a801-7a87-858d-5ed207400002'::uuid
        WHEN 'demo-chen' THEN '019b76da-a801-7a87-858d-5ed207400003'::uuid
        WHEN 'demo-lin' THEN '019b76da-a801-7a87-858d-5ed207400004'::uuid
        WHEN 'demo-fang' THEN '019b76da-a801-7a87-858d-5ed207400005'::uuid
        ELSE CASE WHEN pg_input_is_valid(legacy_id, 'uuid') THEN legacy_id::uuid ELSE (
            -- UUIDv3 in the migration's private namespace for legacy account IDs.
            SELECT encode(set_byte(set_byte(bytes, 6, (get_byte(bytes, 6) & 15) | 48),
                8, (get_byte(bytes, 8) & 63) | 128), 'hex')::uuid
            FROM (SELECT decode(md5(uuid_send('35ede1bd-afbf-46ca-a213-c84300d74907'::uuid)
                || convert_to(legacy_id, 'UTF8')), 'hex') AS bytes) AS digest
        ) END
    END
$$;

ALTER TABLE tenant_members DROP CONSTRAINT tenant_members_user_id_fkey;
ALTER TABLE member_oidc_identities DROP CONSTRAINT member_oidc_identities_user_id_fkey;

ALTER TABLE users ALTER COLUMN id TYPE uuid USING pg_temp.native_user_id(id);
ALTER TABLE tenant_members ALTER COLUMN user_id TYPE uuid USING pg_temp.native_user_id(user_id);
ALTER TABLE member_oidc_identities ALTER COLUMN user_id TYPE uuid USING pg_temp.native_user_id(user_id);

ALTER TABLE tenant_members ADD CONSTRAINT tenant_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id);
ALTER TABLE member_oidc_identities ADD CONSTRAINT member_oidc_identities_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id);

DROP FUNCTION pg_temp.native_user_id(text);
