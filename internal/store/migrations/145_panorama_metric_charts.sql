CREATE TABLE panorama_metric_charts (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    revision bigint NOT NULL CHECK (revision > 0),
    definition jsonb NOT NULL CHECK (jsonb_typeof(definition) = 'object'),
    PRIMARY KEY (tenant_id, view_id, id),
    FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views (tenant_id, id) ON DELETE CASCADE
);
