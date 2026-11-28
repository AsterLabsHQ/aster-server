CREATE TABLE cross_space_relations (
    tenant_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    reverse_name text NOT NULL CHECK (length(btrim(reverse_name)) BETWEEN 1 AND 120),
    source_space_id text NOT NULL,
    source_template_id text,
    source_template_revision bigint,
    source_owns_definition boolean GENERATED ALWAYS AS (source_template_id IS NOT NULL) STORED,
    source_type_id text NOT NULL,
    source_workflow_ids text[] NOT NULL DEFAULT '{}',
    target_space_id text NOT NULL,
    target_template_id text,
    target_template_revision bigint,
    target_owns_definition boolean GENERATED ALWAYS AS (target_template_id IS NOT NULL) STORED,
    target_type_id text NOT NULL,
    target_workflow_ids text[] NOT NULL DEFAULT '{}',
    source_max integer CHECK (source_max BETWEEN 1 AND 10000),
    target_max integer CHECK (target_max BETWEEN 1 AND 10000),
    state text NOT NULL CHECK (state IN ('pending', 'active', 'revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, id, source_space_id, source_type_id, target_space_id, target_type_id),
    FOREIGN KEY (tenant_id, source_space_id) REFERENCES spaces (tenant_id, id),
    FOREIGN KEY (tenant_id, target_space_id) REFERENCES spaces (tenant_id, id),
    FOREIGN KEY (tenant_id, source_space_id, source_template_id, source_template_revision, source_owns_definition)
        REFERENCES project_template_revisions (tenant_id, space_id, template_id, revision, owns_definition),
    FOREIGN KEY (tenant_id, target_space_id, target_template_id, target_template_revision, target_owns_definition)
        REFERENCES project_template_revisions (tenant_id, space_id, template_id, revision, owns_definition),
    CHECK (source_space_id <> target_space_id),
    CHECK ((source_template_id IS NULL) = (source_template_revision IS NULL)),
    CHECK ((target_template_id IS NULL) = (target_template_revision IS NULL)),
    CHECK (cardinality(source_workflow_ids) <= 80 AND array_position(source_workflow_ids, NULL) IS NULL),
    CHECK (cardinality(target_workflow_ids) <= 80 AND array_position(target_workflow_ids, NULL) IS NULL)
);

CREATE INDEX cross_space_relations_by_source ON cross_space_relations (tenant_id, source_space_id, id);
CREATE INDEX cross_space_relations_by_target ON cross_space_relations (tenant_id, target_space_id, id);
CREATE UNIQUE INDEX cross_space_relations_live_name ON cross_space_relations (
    tenant_id, source_space_id, source_template_id, source_type_id,
    target_space_id, target_template_id, target_type_id, name
) NULLS NOT DISTINCT WHERE state <> 'revoked';

CREATE TABLE cross_space_record_links (
    tenant_id text NOT NULL,
    id text NOT NULL,
    relation_id text NOT NULL,
    source_space_id text NOT NULL,
    source_project_id text NOT NULL,
    source_type_id text NOT NULL,
    source_record_id text NOT NULL,
    target_space_id text NOT NULL,
    target_project_id text NOT NULL,
    target_type_id text NOT NULL,
    target_record_id text NOT NULL,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, relation_id, source_project_id, source_record_id, target_project_id, target_record_id),
    FOREIGN KEY (tenant_id, relation_id, source_space_id, source_type_id, target_space_id, target_type_id)
        REFERENCES cross_space_relations (tenant_id, id, source_space_id, source_type_id, target_space_id, target_type_id),
    FOREIGN KEY (tenant_id, source_space_id, source_project_id) REFERENCES projects (tenant_id, space_id, id),
    FOREIGN KEY (tenant_id, target_space_id, target_project_id) REFERENCES projects (tenant_id, space_id, id),
    FOREIGN KEY (tenant_id, source_project_id, source_type_id, source_record_id) REFERENCES records (tenant_id, project_id, type_id, id),
    FOREIGN KEY (tenant_id, target_project_id, target_type_id, target_record_id) REFERENCES records (tenant_id, project_id, type_id, id)
);

CREATE INDEX cross_space_record_links_by_source ON cross_space_record_links (tenant_id, source_project_id, source_record_id, id);
CREATE INDEX cross_space_record_links_by_target ON cross_space_record_links (tenant_id, target_project_id, target_record_id, id);
CREATE INDEX cross_space_record_links_target_cardinality ON cross_space_record_links (tenant_id, relation_id, target_project_id, target_record_id);
