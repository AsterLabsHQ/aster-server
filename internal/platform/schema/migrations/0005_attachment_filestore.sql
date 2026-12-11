-- The previous migration adds nullable metadata for evacuation. The Go
-- migrator fills it per row only after verifying the immutable external copy.
-- On a populated database these checks abort a schema-only upgrade before
-- any legacy bytes can be retired.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM project_attachments
        WHERE external_file_id IS NULL OR content_type IS NULL
            OR upload_expires_at IS NULL OR confirmed_at IS NULL
    ) THEN
        RAISE EXCEPTION 'existing attachment bodies require verified external storage before migration';
    END IF;
END
$$;

-- The legacy writer kept the binding columns when an attachment was removed.
-- The stored field value remains authoritative for archived records and for
-- fields that are absent from the current project definition.
UPDATE project_attachments AS attachment
SET detached_at = GREATEST(attachment.confirmed_at, statement_timestamp()),
    recycle_at = GREATEST(attachment.upload_expires_at,
        GREATEST(attachment.confirmed_at, statement_timestamp()) + interval '1 minute')
FROM records AS record
WHERE (record.tenant_id, record.project_id, record.id) =
      (attachment.tenant_id, attachment.project_id, attachment.record_id)
    AND NOT COALESCE(
        jsonb_typeof(record.attributes -> attachment.field_id) = 'array'
        AND (record.attributes -> attachment.field_id) ? attachment.id,
        false
    );

ALTER TABLE project_attachments
    ALTER COLUMN external_file_id SET NOT NULL,
    ALTER COLUMN content_type SET NOT NULL,
    ALTER COLUMN upload_expires_at SET NOT NULL,
    ADD CONSTRAINT project_attachments_external_file_id_unique UNIQUE (external_file_id),
    ADD CONSTRAINT project_attachments_external_file_id_check CHECK (external_file_id <> ''),
    ADD CONSTRAINT project_attachments_content_type_check CHECK (octet_length(content_type) BETWEEN 1 AND 255),
    ADD CONSTRAINT project_attachments_upload_expiry_check CHECK (
        upload_expires_at > uploaded_at AND upload_expires_at <= expires_at
    ),
    ADD CONSTRAINT project_attachments_confirmation_check CHECK (
        (record_id IS NULL OR confirmed_at IS NOT NULL) AND
        (confirmed_at IS NULL OR confirmed_at BETWEEN uploaded_at AND upload_expires_at)
    ),
    ADD CONSTRAINT project_attachments_detach_check CHECK (
        detached_at IS NULL OR (record_id IS NOT NULL AND detached_at >= confirmed_at)
    ),
    ADD CONSTRAINT project_attachments_recycle_check CHECK (
        (recycle_at IS NOT NULL) = (record_id IS NULL OR detached_at IS NOT NULL) AND
        (recycle_at IS NULL OR (recycle_at >= upload_expires_at AND
            (detached_at IS NULL OR recycle_at >= detached_at)))
    );

-- Retire the body only after the completed external metadata satisfies every
-- constraint above. PostgreSQL removes its historical heap footprint on rewrite.
ALTER TABLE project_attachments
    DROP CONSTRAINT project_attachments_check,
    DROP COLUMN content;

DROP INDEX project_attachments_migration_pending;
DROP INDEX project_attachments_pending_expiry;
CREATE INDEX project_attachments_recycle_due
    ON project_attachments (recycle_at, tenant_id, project_id, id)
    WHERE recycle_at IS NOT NULL;
CREATE INDEX project_attachments_active_binding
    ON project_attachments (tenant_id, project_id, record_id, field_id)
    WHERE record_id IS NOT NULL AND detached_at IS NULL;
