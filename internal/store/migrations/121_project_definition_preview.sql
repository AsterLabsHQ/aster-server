ALTER TABLE project_definition_releases
    ADD COLUMN preview_confirmation_digest text,
    ADD CONSTRAINT project_definition_preview_digest_valid CHECK (
        preview_confirmation_digest IS NULL OR preview_confirmation_digest ~ '^[0-9a-f]{64}$'
    );
