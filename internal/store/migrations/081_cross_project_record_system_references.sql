ALTER TABLE cross_space_record_links
    ADD COLUMN source_record_system_id uuid,
    ADD COLUMN target_record_system_id uuid,
    ADD CONSTRAINT cross_space_links_source_system_id_fk
        FOREIGN KEY (tenant_id, source_project_id, source_record_id, source_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_space_links_target_system_id_fk
        FOREIGN KEY (tenant_id, target_project_id, target_record_id, target_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id);

ALTER TABLE cross_project_plan_dependencies
    ADD COLUMN target_root_record_system_id uuid,
    ADD COLUMN target_record_system_id uuid,
    ADD COLUMN predecessor_root_record_system_id uuid,
    ADD COLUMN predecessor_record_system_id uuid,
    ADD CONSTRAINT cross_project_dependencies_target_root_system_id_fk
        FOREIGN KEY (tenant_id, target_project_id, target_root_record_id, target_root_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_project_dependencies_target_system_id_fk
        FOREIGN KEY (tenant_id, target_project_id, target_record_id, target_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_project_dependencies_predecessor_root_system_id_fk
        FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_root_record_id, predecessor_root_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_project_dependencies_predecessor_system_id_fk
        FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id);

CREATE INDEX cross_project_dependencies_by_target_root_system_id
    ON cross_project_plan_dependencies (tenant_id, target_project_id, target_root_record_system_id, id)
    WHERE target_root_record_system_id IS NOT NULL;
CREATE INDEX cross_project_dependencies_by_predecessor_root_system_id
    ON cross_project_plan_dependencies (tenant_id, predecessor_project_id, predecessor_root_record_system_id, id)
    WHERE predecessor_root_record_system_id IS NOT NULL;

ALTER TABLE cross_project_plan_date_rules
    ADD COLUMN target_root_record_system_id uuid,
    ADD COLUMN target_record_system_id uuid,
    ADD COLUMN source_root_record_system_id uuid,
    ADD COLUMN source_record_system_id uuid,
    ADD CONSTRAINT cross_project_date_rules_target_root_system_id_fk
        FOREIGN KEY (tenant_id, target_project_id, target_root_record_id, target_root_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_project_date_rules_target_system_id_fk
        FOREIGN KEY (tenant_id, target_project_id, target_record_id, target_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_project_date_rules_source_root_system_id_fk
        FOREIGN KEY (tenant_id, source_project_id, source_root_record_id, source_root_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    ADD CONSTRAINT cross_project_date_rules_source_system_id_fk
        FOREIGN KEY (tenant_id, source_project_id, source_record_id, source_record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id);

CREATE INDEX cross_project_date_rules_by_target_root_system_id
    ON cross_project_plan_date_rules (tenant_id, target_project_id, target_root_record_system_id, id)
    WHERE target_root_record_system_id IS NOT NULL;
CREATE INDEX cross_project_date_rules_by_source_root_system_id
    ON cross_project_plan_date_rules (tenant_id, source_project_id, source_root_record_system_id, id)
    WHERE source_root_record_system_id IS NOT NULL;
