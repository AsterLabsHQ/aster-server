ALTER TABLE space_config_audit_events
    ADD COLUMN resource_type text,
    ADD COLUMN resource_id text,
    ADD COLUMN resource_revision bigint,
    ADD CONSTRAINT space_config_audit_resource_shape CHECK (
        (resource_type IS NULL AND resource_id IS NULL AND resource_revision IS NULL)
        OR (resource_type IS NOT NULL AND resource_id IS NOT NULL
            AND resource_type COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND resource_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND (resource_revision IS NULL OR resource_revision > 0))
    );

-- The outbox is only a source for well-formed, matching historical envelopes.
-- An absent or malformed payload must not make audit history unavailable.
WITH candidates AS MATERIALIZED (
    SELECT audit.id, outbox.payload->'resource' AS resource
    FROM space_config_audit_events audit
    JOIN space_config_outbox outbox ON (outbox.tenant_id, outbox.space_id, outbox.event_id, outbox.event_type) =
        (audit.tenant_id, audit.space_id, audit.id, audit.event_type)
    WHERE outbox.schema_version = 1
      AND outbox.payload->'schema_version' = '1'::jsonb
      AND outbox.payload->'tenant_id' = to_jsonb(audit.tenant_id)
      AND outbox.payload->'space_id' = to_jsonb(audit.space_id)
      AND outbox.payload->'event_id' = to_jsonb(audit.id)
      AND outbox.payload->'type' = to_jsonb(audit.event_type)
      AND jsonb_typeof(outbox.payload->'resource') = 'object'
), resources AS (
    SELECT id, resource->>'type' AS type, resource->>'id' AS resource_id, resource ? 'revision' AS has_revision,
        CASE WHEN jsonb_typeof(resource->'revision') = 'number'
            AND (resource->>'revision') COLLATE "C" ~ '^[1-9][0-9]{0,18}$'
            AND resource->'revision' <= '9223372036854775807'::jsonb
            THEN (resource->>'revision')::bigint END AS revision
    FROM candidates
    WHERE jsonb_typeof(resource->'type') = 'string' AND (resource->>'type') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND jsonb_typeof(resource->'id') = 'string' AND (resource->>'id') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
)
UPDATE space_config_audit_events audit
SET resource_type = resources.type, resource_id = resources.resource_id, resource_revision = resources.revision
FROM resources
WHERE audit.id = resources.id AND (NOT resources.has_revision OR resources.revision IS NOT NULL);

-- A receiving space can see the event, but may only filter or identify local actors.
CREATE FUNCTION space_config_audit_actor_is_local(event_type text, scope_space text, details jsonb)
RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog AS $$
    SELECT details->'initiatedHere' IS DISTINCT FROM 'false'::jsonb
       AND (NOT starts_with(event_type, 'space.cross_space_')
            OR details->'initiatedHere' IS NOT DISTINCT FROM 'true'::jsonb)
       AND (event_type <> 'space.template_sync_detached'
            OR details->>'detachedFromSpaceId' IS NOT DISTINCT FROM scope_space)
$$;

CREATE INDEX space_config_audit_chronology ON space_config_audit_events (tenant_id, space_id, occurred_at DESC, id DESC);
CREATE INDEX space_config_audit_by_type ON space_config_audit_events (tenant_id, space_id, event_type, occurred_at DESC, id DESC);
CREATE INDEX space_config_audit_by_member ON space_config_audit_events (tenant_id, space_id, actor_member_id, occurred_at DESC, id DESC)
    WHERE actor_member_id IS NOT NULL AND space_config_audit_actor_is_local(event_type, space_id, details);
