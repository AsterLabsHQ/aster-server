CREATE TABLE cross_space_node_sync_directions (
    tenant_id text NOT NULL,
    relation_id text NOT NULL,
    direction text NOT NULL CHECK (direction IN ('source_to_target', 'target_to_source')),
    grant_revision bigint NOT NULL DEFAULT 0 CHECK (grant_revision >= 0),
    grant_enabled boolean NOT NULL DEFAULT false,
    grant_nodes jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(grant_nodes) = 'array'),
    rule_revision bigint NOT NULL DEFAULT 0 CHECK (rule_revision >= 0),
    rule_grant_revision bigint NOT NULL DEFAULT 0 CHECK (rule_grant_revision >= 0),
    rule_enabled boolean NOT NULL DEFAULT false,
    rules jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(rules) = 'array'),
    PRIMARY KEY (tenant_id, relation_id, direction),
    FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations (tenant_id, id),
    CHECK (jsonb_array_length(grant_nodes) <= 80),
    CHECK (jsonb_array_length(rules) <= 80),
    CHECK (NOT grant_enabled OR (grant_revision > 0 AND jsonb_array_length(grant_nodes) > 0)),
    CHECK (NOT rule_enabled OR (rule_revision > 0 AND rule_grant_revision > 0 AND jsonb_array_length(rules) > 0)),
    CHECK (rule_grant_revision <= grant_revision)
);
