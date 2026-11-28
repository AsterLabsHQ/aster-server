ALTER TABLE records
    ADD CONSTRAINT records_project_record_system_id_unique UNIQUE (tenant_id, project_id, id, system_id);

ALTER TABLE tasks
    ADD COLUMN record_system_id uuid,
    ADD COLUMN owner_system_id uuid,
    ADD CONSTRAINT tasks_owner_system_id_requires_owner CHECK (owner_system_id IS NULL OR owner_id IS NOT NULL),
    ADD CONSTRAINT tasks_record_system_id_fk FOREIGN KEY (tenant_id, project_id, id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT tasks_owner_system_id_fk FOREIGN KEY (tenant_id, project_id, owner_id, owner_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id);

CREATE INDEX tasks_by_owner_system_id ON tasks (tenant_id, project_id, owner_system_id, id)
    WHERE owner_system_id IS NOT NULL;
CREATE INDEX tasks_by_record_system_id ON tasks (tenant_id, project_id, record_system_id)
    WHERE record_system_id IS NOT NULL;

ALTER TABLE record_links
    ADD COLUMN source_system_id uuid,
    ADD COLUMN target_system_id uuid,
    ADD CONSTRAINT record_links_source_system_id_fk FOREIGN KEY (tenant_id, project_id, source_id, source_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT record_links_target_system_id_fk FOREIGN KEY (tenant_id, project_id, target_id, target_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id);
