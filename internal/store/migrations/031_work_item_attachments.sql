ALTER TABLE field_defs DROP CONSTRAINT field_defs_kind_check;
ALTER TABLE field_defs ADD CONSTRAINT field_defs_kind_check
    CHECK (kind IN ('text', 'number', 'select', 'boolean', 'multi_select', 'date', 'date_range',
        'percentage', 'url', 'member', 'multi_member', 'rich_text', 'tags', 'attachment'));

CREATE TABLE project_attachments (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    file_name text NOT NULL CHECK (octet_length(file_name) BETWEEN 1 AND 255
        AND btrim(file_name) NOT IN ('', '.', '..') AND strpos(file_name, '/') = 0 AND strpos(file_name, chr(92)) = 0),
    size_bytes integer NOT NULL CHECK (size_bytes BETWEEN 1 AND 10485760),
    sha256 bytea NOT NULL CHECK (octet_length(sha256) = 32),
    content bytea NOT NULL CHECK (octet_length(content) = size_bytes),
    uploader_member_id text,
    uploader_installation_id text,
    uploaded_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL CHECK (expires_at > uploaded_at),
    record_id text,
    field_id text CHECK (field_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, uploader_member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, uploader_installation_id) REFERENCES application_installations (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id),
    CHECK ((uploader_member_id IS NULL) <> (uploader_installation_id IS NULL)),
    CHECK ((record_id IS NULL) = (field_id IS NULL))
);

CREATE INDEX project_attachments_pending_expiry ON project_attachments (tenant_id, project_id, expires_at)
    WHERE record_id IS NULL;
