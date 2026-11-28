ALTER TABLE module_defs
    ADD COLUMN hidden boolean NOT NULL DEFAULT false,
    ADD COLUMN icon text CHECK (icon IN ('layers', 'list', 'board', 'box', 'bookmark', 'clipboard')),
    ADD COLUMN default_view_id text,
    ADD CONSTRAINT module_defs_default_view_fk FOREIGN KEY (tenant_id, project_id, default_view_id)
        REFERENCES project_views (tenant_id, project_id, id) ON DELETE RESTRICT;

CREATE INDEX module_defs_by_default_view ON module_defs (tenant_id, project_id, default_view_id)
    WHERE default_view_id IS NOT NULL;
