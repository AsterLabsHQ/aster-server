-- aster:phase=expand
-- Cross-project move provenance: each moved work item keeps its original row
-- terminated in its source project and points to the new work item created in
-- the target project.
CREATE TABLE record_moves (
    tenant_id text NOT NULL,
    source_project_id text NOT NULL,
    source_record_id uuid NOT NULL,
    target_project_id text,
    target_record_id uuid,
    moved_by_member_id text NOT NULL CHECK (moved_by_member_id <> ''),
    moved_at timestamp with time zone NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, source_project_id, source_record_id),
    CONSTRAINT record_moves_target_pair_check CHECK ((target_project_id IS NULL) = (target_record_id IS NULL)),
    CONSTRAINT record_moves_target_unique UNIQUE (tenant_id, target_project_id, target_record_id),
    CONSTRAINT record_moves_distinct_projects_check CHECK (source_project_id IS DISTINCT FROM target_project_id),
    CONSTRAINT record_moves_source_record_fkey FOREIGN KEY (tenant_id, source_project_id, source_record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_moves_target_record_fkey FOREIGN KEY (tenant_id, target_project_id, target_record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE SET NULL (target_project_id, target_record_id)
);
