ALTER TABLE projects ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;
ALTER TABLE spaces ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;
ALTER TABLE records ADD COLUMN updated_at timestamptz;

-- Recover only project creation times backed by a committed creation event.
WITH known_creations AS (
    SELECT p.tenant_id, p.id, birth.occurred_at
    FROM projects p
    CROSS JOIN LATERAL (
        SELECT a.occurred_at
        FROM audit_events a
        WHERE (a.tenant_id, a.project_id, a.resource_type, a.resource_id) = (p.tenant_id, p.id, 'project', p.id)
          AND a.event_type = 'project.created' AND a.resource_revision = 1
        ORDER BY a.occurred_at LIMIT 1
    ) birth
)
UPDATE projects p
SET created_at = known.occurred_at
FROM known_creations known
WHERE (p.tenant_id, p.id) = (known.tenant_id, known.id);

ALTER TABLE projects
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT projects_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE spaces
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT spaces_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE records
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT records_timestamp_order CHECK (updated_at >= created_at);

CREATE FUNCTION set_core_entity_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.created_at);
    RETURN NEW;
END;
$$;

CREATE TRIGGER projects_touch_updated_at BEFORE UPDATE OF
    name, space_id, current_config_revision, template_id, template_revision ON projects FOR EACH ROW
WHEN ((OLD.name, OLD.space_id, OLD.current_config_revision, OLD.template_id, OLD.template_revision)
    IS DISTINCT FROM (NEW.name, NEW.space_id, NEW.current_config_revision, NEW.template_id, NEW.template_revision))
EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER spaces_touch_updated_at BEFORE UPDATE OF
    name, icon_key, base_time_zone, show_late_nodes, settings_revision ON spaces FOR EACH ROW
WHEN ((OLD.name, OLD.icon_key, OLD.base_time_zone, OLD.show_late_nodes, OLD.settings_revision)
    IS DISTINCT FROM (NEW.name, NEW.icon_key, NEW.base_time_zone, NEW.show_late_nodes, NEW.settings_revision))
EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER records_touch_updated_at BEFORE UPDATE OF revision ON records FOR EACH ROW
WHEN (OLD.revision IS DISTINCT FROM NEW.revision)
EXECUTE FUNCTION set_core_entity_updated_at();
