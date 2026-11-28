CREATE INDEX records_by_archive ON records (tenant_id, project_id, archived_at DESC, id DESC)
    WHERE archived_at IS NOT NULL;
