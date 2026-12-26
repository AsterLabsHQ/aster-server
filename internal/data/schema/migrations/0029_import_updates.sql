-- aster:phase=expand
-- Support update-mode work item import sessions, per-row updated/unchanged
-- execution outcomes, and updated/unchanged completion counters.

ALTER TABLE record_import_sessions
    ADD COLUMN mode text NOT NULL DEFAULT 'create',
    ADD COLUMN updated_rows integer NOT NULL DEFAULT 0,
    ADD COLUMN unchanged_rows integer NOT NULL DEFAULT 0;

ALTER TABLE record_import_sessions
    ADD CONSTRAINT record_import_sessions_mode_check CHECK (mode IN ('create', 'update')) NOT VALID,
    DROP CONSTRAINT IF EXISTS record_import_sessions_counts_check,
    ADD CONSTRAINT record_import_sessions_counts_check CHECK (
        total_rows >= 0 AND total_rows <= 5000
        AND valid_rows >= 0 AND error_rows >= 0
        AND created_rows >= 0 AND updated_rows >= 0 AND unchanged_rows >= 0
        AND failed_rows >= 0 AND skipped_rows >= 0
        AND created_rows + updated_rows + unchanged_rows + failed_rows + skipped_rows <= total_rows
    ) NOT VALID;

ALTER TABLE record_import_sessions
    VALIDATE CONSTRAINT record_import_sessions_mode_check,
    VALIDATE CONSTRAINT record_import_sessions_counts_check;

ALTER TABLE record_import_rows
    ADD COLUMN preview_target_id uuid,
    ADD COLUMN preview_digest text,
    DROP CONSTRAINT IF EXISTS record_import_rows_status_check,
    ADD CONSTRAINT record_import_rows_status_check CHECK (
        execution_status IN ('pending', 'created', 'updated', 'unchanged', 'failed', 'skipped')
    ) NOT VALID;

ALTER TABLE record_import_rows
    VALIDATE CONSTRAINT record_import_rows_status_check;

CREATE OR REPLACE FUNCTION project_customer_record_import_event(scope_tenant text, scope_project text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT event_payload
    FROM record_import_sessions s
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (s.tenant_id, s.project_id, s.type_id)
    WHERE (s.tenant_id, s.project_id, s.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = '"work_item.import_completed"'::jsonb
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"record_import"'::jsonb
      AND (
          event_payload->'data' = jsonb_build_object(
              'importId', s.id::text,
              'mode', s.mode,
              'typeId', s.type_id,
              'status', s.status,
              'totalRows', s.total_rows,
              'createdRows', s.created_rows,
              'updatedRows', s.updated_rows,
              'unchangedRows', s.unchanged_rows,
              'failedRows', s.failed_rows,
              'skippedRows', s.skipped_rows)
          OR (s.mode = 'create' AND s.updated_rows = 0 AND s.unchanged_rows = 0
              AND event_payload->'data' = jsonb_build_object(
                  'importId', s.id::text,
                  'typeId', s.type_id,
                  'status', s.status,
                  'totalRows', s.total_rows,
                  'createdRows', s.created_rows,
                  'failedRows', s.failed_rows,
                  'skippedRows', s.skipped_rows))
      )
      AND project_public_record_type_allows(kind.visibility, kind.read_group_ids)
$$;
