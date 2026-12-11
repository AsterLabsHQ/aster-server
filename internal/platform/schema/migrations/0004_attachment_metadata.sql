ALTER TABLE project_attachments
    ADD COLUMN external_file_id text,
    ADD COLUMN content_type text,
    ADD COLUMN upload_expires_at timestamptz,
    ADD COLUMN confirmed_at timestamptz,
    ADD COLUMN detached_at timestamptz,
    ADD COLUMN recycle_at timestamptz;

CREATE INDEX project_attachments_migration_pending
    ON project_attachments (tenant_id, project_id, id)
    WHERE external_file_id IS NULL;
