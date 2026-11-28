CREATE TABLE space_config_copies (
    tenant_id text NOT NULL,
    target_space_id text NOT NULL,
    source_space_id text NOT NULL,
    source_release_revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    idempotency_key text CHECK (idempotency_key ~ '^[A-Za-z0-9_.-]{1,128}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, target_space_id),
    UNIQUE (tenant_id, actor_member_id, idempotency_key),
    FOREIGN KEY (tenant_id, target_space_id) REFERENCES spaces (tenant_id, id),
    FOREIGN KEY (tenant_id, source_space_id, source_release_revision)
        REFERENCES space_config_releases (tenant_id, space_id, revision),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id),
    CHECK (target_space_id <> source_space_id)
);

ALTER TABLE space_config_audit_events
    ALTER COLUMN release_revision DROP NOT NULL,
    ADD FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id),
    ADD CONSTRAINT space_config_event_release_scope CHECK (
        (event_type <> 'space.config_published' OR release_revision IS NOT NULL)
        AND (event_type <> 'space.config_copied' OR release_revision IS NULL)
    );
