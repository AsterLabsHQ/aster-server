ALTER TABLE project_views ADD CONSTRAINT project_views_fixed_scope_shape CHECK (
    NOT (settings ? 'recordIds') AND (NOT (settings ? 'scope') OR (
        settings->'scope' = '"fixed"'::jsonb
        AND jsonb_typeof(settings->'typeId') IS NOT DISTINCT FROM 'string'
        AND length(settings->>'typeId') > 0
    ))
);

CREATE FUNCTION preserve_project_view_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.settings->'scope' IS DISTINCT FROM NEW.settings->'scope'
        OR (OLD.settings->>'scope' = 'fixed' AND OLD.settings->'typeId' IS DISTINCT FROM NEW.settings->'typeId') THEN
        RAISE EXCEPTION 'project view scope and fixed view type are immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER project_views_preserve_scope BEFORE UPDATE OF settings ON project_views
FOR EACH ROW EXECUTE FUNCTION preserve_project_view_scope();

CREATE TABLE project_view_records (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_id text NOT NULL,
    record_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, view_id, record_id),
    FOREIGN KEY (tenant_id, project_id, view_id) REFERENCES project_views (tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);

CREATE INDEX project_view_records_by_record ON project_view_records (tenant_id, project_id, record_id, view_id);
