CREATE TABLE record_node_attempts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    node_id text NOT NULL,
    attempt integer NOT NULL CHECK (attempt > 0),
    position bigint GENERATED ALWAYS AS IDENTITY,
    snapshot jsonb NOT NULL CHECK (
        jsonb_typeof(snapshot) = 'object'
        AND (snapshot->'nodeId') IS NOT DISTINCT FROM to_jsonb(node_id)
        AND (snapshot->'attempt') IS NOT DISTINCT FROM to_jsonb(attempt)
    ),
    current_node_id text GENERATED ALWAYS AS (CASE WHEN snapshot->>'invalidatedAt' IS NULL THEN node_id END) STORED,
    PRIMARY KEY (tenant_id, project_id, record_id, node_id, attempt),
    CONSTRAINT record_node_attempts_current_unique UNIQUE (tenant_id, project_id, record_id, current_node_id) DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);

CREATE INDEX record_node_attempts_by_position ON record_node_attempts (tenant_id, project_id, record_id, position);

CREATE INDEX record_node_attempts_active ON record_node_attempts (tenant_id, project_id, record_id, position)
    WHERE current_node_id IS NOT NULL AND snapshot->>'state' = 'active';
