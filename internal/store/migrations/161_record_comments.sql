CREATE TABLE record_comments (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    record_system_id uuid,
    author_member_id text,
    body text NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 16000),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    deleted_at timestamptz,
    deleted_by_member_id text,
    FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, author_member_id)
        REFERENCES tenant_members (tenant_id, id) ON DELETE SET NULL (author_member_id),
    FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CHECK (updated_at >= created_at),
    CHECK (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL)
);

CREATE INDEX record_comments_scope ON record_comments (tenant_id, project_id, record_id, created_at DESC, id DESC);
CREATE INDEX audit_events_record_comment_history ON audit_events
    (tenant_id, project_id, (details->>'recordId'), occurred_at DESC, id DESC)
    WHERE resource_type = 'record_comment';
