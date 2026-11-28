ALTER TABLE records
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT record_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    ADD CONSTRAINT record_deleted_actor_requires_time CHECK (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL);

CREATE INDEX records_by_deletion ON records (tenant_id, project_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;
