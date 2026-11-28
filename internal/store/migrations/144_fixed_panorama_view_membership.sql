ALTER TABLE panorama_views ADD CONSTRAINT panorama_views_fixed_scope_shape CHECK (
    NOT (settings ? 'records') AND (NOT (settings ? 'scope') OR settings->'scope' = '"fixed"'::jsonb)
);

CREATE FUNCTION preserve_panorama_view_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.settings->'scope' IS DISTINCT FROM NEW.settings->'scope' THEN
        RAISE EXCEPTION 'panorama view scope is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER panorama_views_preserve_scope BEFORE UPDATE OF settings ON panorama_views
FOR EACH ROW EXECUTE FUNCTION preserve_panorama_view_scope();

CREATE TABLE panorama_view_records (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    PRIMARY KEY (tenant_id, view_id, project_id, record_id),
    FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);

CREATE INDEX panorama_view_records_by_record ON panorama_view_records (tenant_id, project_id, record_id, view_id);
