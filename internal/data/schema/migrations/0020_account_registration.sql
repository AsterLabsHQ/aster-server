-- aster:phase=expand
-- Platform registration settings, self-service organization ownership, and registration verification codes.
CREATE TABLE platform_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    registration_open boolean NOT NULL,
    organization_creation text NOT NULL CHECK (organization_creation IN ('any_account', 'platform_admin')),
    allowed_methods text[] NOT NULL CHECK (
        COALESCE(array_ndims(allowed_methods), 0) = 1
        AND cardinality(allowed_methods) BETWEEN 1 AND 3
        AND allowed_methods <@ ARRAY['password', 'code', 'sso']::text[]
        AND allowed_methods && ARRAY['password', 'code']::text[]
    ),
    revision bigint NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_by_user_id uuid REFERENCES users(id)
);

ALTER TABLE tenants
    ADD COLUMN created_by_user_id uuid,
    ADD CONSTRAINT tenants_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES users(id),
    DROP CONSTRAINT tenants_slug_check,
    ADD CONSTRAINT tenants_slug_check CHECK (
        (slug COLLATE "C") ~ '^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$'
        AND slug NOT IN (
            'account', 'api', 'www', 'admin',
            'static', 'assets', 'cdn', 'mail', 'smtp', 'app',
            'login', 'sso', 'auth', 'status', 'help', 'docs',
            'support', 'platform', 'system', 'root'
        )
    );

CREATE INDEX tenants_by_creator ON tenants (created_by_user_id)
    WHERE created_by_user_id IS NOT NULL;

ALTER TABLE verification_challenges
    DROP CONSTRAINT verification_challenges_purpose_check,
    ADD CONSTRAINT verification_challenges_purpose_check
        CHECK (purpose IN ('sign_in', 'reset_password', 'add_contact', 'register'));

ALTER TABLE users
    DROP CONSTRAINT users_creation_provenance,
    ADD CONSTRAINT users_creation_provenance CHECK (
        (creation_source = 'tenant_admin' AND created_by_tenant_id IS NOT NULL AND created_by_member_id IS NOT NULL)
        OR (creation_source = 'sso' AND created_by_user_id IS NULL AND created_by_tenant_id IS NOT NULL AND created_by_member_id IS NULL)
        OR (creation_source IN ('operator', 'database', 'self_registration') AND created_by_user_id IS NULL AND created_by_tenant_id IS NULL AND created_by_member_id IS NULL));
