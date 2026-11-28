CREATE TABLE project_cross_space_field_binding_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_cross_space_field_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL CHECK (type_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    field_id text NOT NULL CHECK (field_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    relation_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, type_id, field_id),
    UNIQUE (tenant_id, project_id, type_id, relation_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES project_cross_space_field_binding_revisions (tenant_id, project_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations (tenant_id, id)
);
