ALTER TABLE tenant_members ADD COLUMN updated_at timestamptz;
ALTER TABLE tenant_permission_groups ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;
ALTER TABLE tenant_departments ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;
ALTER TABLE space_business_lines ADD COLUMN created_at timestamptz, ADD COLUMN updated_at timestamptz;

-- A retained disable time describes the current inactive membership. Active rows can have been re-enabled.
UPDATE tenant_members SET updated_at = disabled_at
WHERE disabled_at IS NOT NULL AND (created_at IS NULL OR disabled_at >= created_at);

-- Tenant and space groups have separate histories. Both identify the exact group revision.
WITH space_changes AS (
    SELECT g.tenant_id, g.id, g.revision, audit.resource_revision, min(audit.occurred_at) AS occurred_at
    FROM tenant_permission_groups g
    JOIN space_config_audit_events audit ON (audit.tenant_id, audit.space_id, audit.resource_type, audit.resource_id) =
        (g.tenant_id, g.space_id, 'space_user_group', g.id)
    WHERE audit.resource_revision IN (1, g.revision)
      AND audit.event_type = CASE WHEN audit.resource_revision = 1 THEN 'space.user_group_created' ELSE 'space.user_group_updated' END
      AND audit.details #> '{after,id}' = to_jsonb(g.id)
      AND audit.details #> '{after,spaceId}' = to_jsonb(g.space_id)
      AND audit.details #> '{after,revision}' = to_jsonb(audit.resource_revision)
    GROUP BY g.tenant_id, g.id, g.revision, audit.resource_revision HAVING count(*) = 1
), known_times AS (
    SELECT g.tenant_id, g.id, first_change.occurred_at AS created_at, current_change.occurred_at AS updated_at
    FROM tenant_permission_groups g
    LEFT JOIN tenant_permission_group_events first_change
      ON (first_change.tenant_id, first_change.group_id, first_change.revision) = (g.tenant_id, g.id, 1)
    LEFT JOIN tenant_permission_group_events current_change
      ON (current_change.tenant_id, current_change.group_id, current_change.revision) = (g.tenant_id, g.id, g.revision)
    WHERE g.space_id IS NULL AND (first_change.occurred_at IS NOT NULL OR current_change.occurred_at IS NOT NULL)
    UNION ALL
    SELECT tenant_id, id, max(occurred_at) FILTER (WHERE resource_revision = 1),
           max(occurred_at) FILTER (WHERE resource_revision = revision)
    FROM space_changes GROUP BY tenant_id, id
)
UPDATE tenant_permission_groups g
SET created_at = known.created_at,
    updated_at = CASE WHEN known.created_at IS NULL OR known.updated_at >= known.created_at THEN known.updated_at END
FROM known_times known WHERE (g.tenant_id, g.id) = (known.tenant_id, known.id);

ALTER TABLE tenant_members ADD CONSTRAINT tenant_members_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE tenant_permission_groups
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT tenant_permission_groups_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE tenant_departments
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT tenant_departments_timestamp_order CHECK (updated_at >= created_at);
ALTER TABLE space_business_lines
    ALTER COLUMN created_at SET DEFAULT statement_timestamp(),
    ALTER COLUMN updated_at SET DEFAULT statement_timestamp(),
    ADD CONSTRAINT space_business_lines_timestamp_order CHECK (updated_at >= created_at);

CREATE FUNCTION set_tenant_member_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.updated_at := COALESCE(NEW.updated_at, GREATEST(NEW.created_at, NEW.disabled_at));
    ELSIF NEW.disabled_at IS DISTINCT FROM OLD.disabled_at THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.created_at, NEW.disabled_at);
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER tenant_members_touch_updated_at BEFORE INSERT OR UPDATE OF disabled_at ON tenant_members
FOR EACH ROW EXECUTE FUNCTION set_tenant_member_updated_at();

CREATE TRIGGER tenant_permission_groups_touch_updated_at BEFORE UPDATE OF name, revision, active, space_id ON tenant_permission_groups
FOR EACH ROW WHEN ((OLD.name, OLD.revision, OLD.active, OLD.space_id)
    IS DISTINCT FROM (NEW.name, NEW.revision, NEW.active, NEW.space_id))
EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER tenant_departments_touch_updated_at BEFORE UPDATE OF name, department_key, parent_id, active ON tenant_departments
FOR EACH ROW WHEN ((OLD.name, OLD.department_key, OLD.parent_id, OLD.active)
    IS DISTINCT FROM (NEW.name, NEW.department_key, NEW.parent_id, NEW.active))
EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER space_business_lines_touch_updated_at BEFORE UPDATE OF name, parent_id, sort_position, active, routing_key ON space_business_lines
FOR EACH ROW WHEN ((OLD.name, OLD.parent_id, OLD.sort_position, OLD.active, OLD.routing_key)
    IS DISTINCT FROM (NEW.name, NEW.parent_id, NEW.sort_position, NEW.active, NEW.routing_key))
EXECUTE FUNCTION set_core_entity_updated_at();
