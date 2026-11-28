ALTER TABLE records
    ADD COLUMN system_id uuid,
    ADD CONSTRAINT records_project_system_id_unique UNIQUE (tenant_id, project_id, system_id);
