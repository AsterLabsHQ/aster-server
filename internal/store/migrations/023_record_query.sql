CREATE INDEX records_query_created ON records (tenant_id, project_id, created_at, id)
    WHERE archived_at IS NULL;

CREATE INDEX records_query_title ON records (tenant_id, project_id, (lower(title) COLLATE "C"), id)
    WHERE archived_at IS NULL;
