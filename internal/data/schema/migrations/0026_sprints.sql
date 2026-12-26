-- aster:phase=expand
-- Scope history of sprint work items: one row per stay of a linked item inside
-- a started sprint, plus its final status category and estimate on completion.
CREATE TABLE sprint_scope_entries (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    sprint_id uuid NOT NULL,
    record_id uuid NOT NULL,
    seq integer NOT NULL CHECK (seq > 0),
    added_at timestamp with time zone NOT NULL,
    initial boolean NOT NULL DEFAULT false,
    removed_at timestamp with time zone,
    estimate_minutes integer,
    final_category text CHECK (final_category IS NULL OR final_category IN ('todo', 'in_progress', 'done', 'terminated')),
    final_estimate_minutes integer,
    PRIMARY KEY (tenant_id, project_id, sprint_id, record_id, seq),
    CONSTRAINT sprint_scope_entries_distinct_records_check CHECK (sprint_id <> record_id),
    CONSTRAINT sprint_scope_entries_interval_check CHECK (removed_at IS NULL OR removed_at >= added_at),
    CONSTRAINT sprint_scope_entries_estimate_check CHECK (estimate_minutes IS NULL OR estimate_minutes >= 0),
    CONSTRAINT sprint_scope_entries_final_estimate_check CHECK (final_estimate_minutes IS NULL OR final_estimate_minutes >= 0),
    CONSTRAINT sprint_scope_entries_final_requires_open_check CHECK (final_category IS NULL OR removed_at IS NULL),
    CONSTRAINT sprint_scope_entries_final_estimate_requires_category_check CHECK (final_estimate_minutes IS NULL OR final_category IS NOT NULL),
    CONSTRAINT sprint_scope_entries_sprint_fkey FOREIGN KEY (tenant_id, project_id, sprint_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT sprint_scope_entries_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX sprint_scope_entries_open_stay_idx
    ON sprint_scope_entries (tenant_id, project_id, sprint_id, record_id)
    WHERE removed_at IS NULL;

CREATE INDEX sprint_scope_entries_open_record_idx
    ON sprint_scope_entries (tenant_id, project_id, record_id)
    WHERE removed_at IS NULL;
