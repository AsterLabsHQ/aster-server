CREATE TABLE automation_template_activations (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    preset_id text NOT NULL CHECK (preset_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    project_config_revision bigint NOT NULL,
    rule_id text NOT NULL,
    activated_rule_revision bigint NOT NULL CHECK (activated_rule_revision = 1),
    PRIMARY KEY (tenant_id, project_id, preset_id),
    UNIQUE (tenant_id, project_id, rule_id),
    FOREIGN KEY (tenant_id, project_id, project_config_revision) REFERENCES project_config_revisions (tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, project_id, rule_id, activated_rule_revision)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision)
);
