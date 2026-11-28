ALTER TABLE project_template_revisions
    ADD CONSTRAINT project_template_revisions_scoped_release
    UNIQUE (tenant_id, template_id, scope_space_id, revision, space_release_revision);

CREATE TABLE space_template_copies (
    tenant_id text NOT NULL,
    target_space_id text NOT NULL,
    target_space_release_revision bigint NOT NULL,
    target_template_id text NOT NULL,
    target_template_revision bigint NOT NULL,
    source_space_id text NOT NULL,
    source_space_release_revision bigint NOT NULL,
    source_template_id text NOT NULL,
    source_template_revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    idempotency_key text CHECK (idempotency_key ~ '^[A-Za-z0-9_.-]{1,128}$'),
    request_hash bytea NOT NULL CHECK (octet_length(request_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, target_space_id),
    UNIQUE (tenant_id, actor_member_id, idempotency_key),
    FOREIGN KEY (tenant_id, target_template_id, target_space_id, target_template_revision, target_space_release_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, scope_space_id, revision, space_release_revision),
    FOREIGN KEY (tenant_id, source_template_id, source_space_id, source_template_revision, source_space_release_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, scope_space_id, revision, space_release_revision),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id),
    CHECK (target_space_id <> source_space_id)
);
