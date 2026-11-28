CREATE TABLE space_template_sync_links (
    tenant_id text NOT NULL,
    id text NOT NULL,
    source_space_id text NOT NULL,
    target_space_id text NOT NULL,
    source_template_id text NOT NULL,
    initial_template_revision bigint NOT NULL,
    initial_space_release_revision bigint NOT NULL,
    applied_template_revision bigint NOT NULL,
    applied_space_release_revision bigint NOT NULL,
    selections jsonb NOT NULL CHECK (jsonb_typeof(selections) = 'array' AND jsonb_array_length(selections) > 0),
    mappings jsonb NOT NULL CHECK (jsonb_typeof(mappings) = 'array' AND jsonb_array_length(mappings) > 0),
    created_by_member_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    detached_at timestamptz,
    last_attempted_source_revision bigint,
    last_attempted_target_draft_revision bigint CHECK (last_attempted_target_draft_revision > 0),
    last_issue_code text,
    last_issue_message text,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, target_space_id, id),
    FOREIGN KEY (tenant_id, target_space_id) REFERENCES spaces (tenant_id, id),
    FOREIGN KEY (tenant_id, source_template_id, source_space_id, initial_template_revision, initial_space_release_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, scope_space_id, revision, space_release_revision),
    FOREIGN KEY (tenant_id, source_template_id, source_space_id, applied_template_revision, applied_space_release_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, scope_space_id, revision, space_release_revision),
    FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members (tenant_id, id),
    CHECK (source_space_id <> target_space_id),
    CHECK (applied_template_revision >= initial_template_revision),
    CHECK (last_attempted_source_revision IS NULL OR last_attempted_source_revision > applied_template_revision),
    CHECK (num_nonnulls(last_attempted_source_revision, last_issue_code, last_issue_message) IN (0, 3)),
    CHECK (last_attempted_target_draft_revision IS NULL OR last_attempted_source_revision IS NOT NULL)
);

CREATE INDEX space_template_sync_by_source
    ON space_template_sync_links (tenant_id, source_space_id, source_template_id, id);
CREATE INDEX space_template_sync_pending
    ON space_template_sync_links (tenant_id, source_template_id, applied_template_revision)
    WHERE detached_at IS NULL;

CREATE TABLE space_template_sync_claims (
    tenant_id text NOT NULL,
    target_space_id text NOT NULL,
    link_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('type', 'field', 'role', 'workflow', 'form', 'relation', 'rollup')),
    target_item_id text NOT NULL CHECK (target_item_id ~ '^[a-zA-Z0-9_.-]{1,128}$'),
    PRIMARY KEY (tenant_id, target_space_id, kind, target_item_id),
    FOREIGN KEY (tenant_id, target_space_id, link_id)
        REFERENCES space_template_sync_links (tenant_id, target_space_id, id)
);

CREATE INDEX space_template_sync_claims_by_link ON space_template_sync_claims (tenant_id, target_space_id, link_id);

ALTER TABLE space_config_audit_events
    ALTER COLUMN actor_member_id DROP NOT NULL,
    ADD COLUMN actor_space_template_sync_link_id text,
    ADD CONSTRAINT space_config_audit_sync_link_fk FOREIGN KEY (tenant_id, space_id, actor_space_template_sync_link_id)
        REFERENCES space_template_sync_links (tenant_id, target_space_id, id),
    ADD CONSTRAINT space_config_audit_actor_required
        CHECK (num_nonnulls(actor_member_id, actor_space_template_sync_link_id) = 1);
