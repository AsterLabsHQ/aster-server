-- aster:phase=expand
-- Per-row update targets, preview checks and execution outcomes.
ALTER TABLE record_import_rows
    ADD COLUMN preview_target_id uuid,
    ADD COLUMN preview_digest text,
    ADD CONSTRAINT record_import_rows_status_check CHECK (
        execution_status IN ('pending', 'created', 'updated', 'unchanged', 'failed', 'skipped')
    );
