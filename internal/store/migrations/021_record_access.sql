ALTER TABLE entity_types ADD COLUMN visibility text NOT NULL DEFAULT 'project'
    CHECK (visibility IN ('project', 'participants'));

ALTER TABLE field_defs
    ADD COLUMN read_role_ids text[] NOT NULL DEFAULT '{}'
        CHECK (cardinality(read_role_ids) <= 80 AND array_position(read_role_ids, NULL) IS NULL),
    ADD COLUMN write_role_ids text[] NOT NULL DEFAULT '{}'
        CHECK (cardinality(write_role_ids) <= 80 AND array_position(write_role_ids, NULL) IS NULL);

ALTER TABLE records ADD COLUMN created_by_member_id text;
ALTER TABLE records ADD FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members (tenant_id, id);

-- Only an unambiguous member-authored creation audit establishes an older record's creator.
WITH creators AS (
    SELECT tenant_id, project_id, resource_id, min(actor_member_id) AS member_id
    FROM audit_events
    WHERE resource_type = 'work_item' AND event_type = 'work_item.created'
    GROUP BY tenant_id, project_id, resource_id
    HAVING count(actor_member_id) = count(*) AND count(DISTINCT actor_member_id) = 1
)
UPDATE records r SET created_by_member_id = creators.member_id FROM creators
WHERE (r.tenant_id, r.project_id, r.id) = (creators.tenant_id, creators.project_id, creators.resource_id);

ALTER TABLE event_outbox
    ADD COLUMN customer_visible boolean NOT NULL DEFAULT true,
    ADD COLUMN customer_payload jsonb CHECK (customer_payload IS NULL OR jsonb_typeof(customer_payload) = 'object');

-- This projection only removes data, so applying current policy to an older snapshot cannot reintroduce metadata.
CREATE FUNCTION project_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE source_type
        WHEN 'work_item.created' THEN CASE WHEN NOT EXISTS (
            SELECT 1 FROM records owner
            JOIN entity_types owner_type ON (owner_type.tenant_id, owner_type.project_id, owner_type.id)
                = (owner.tenant_id, owner.project_id, owner.type_id)
            WHERE (owner.tenant_id, owner.project_id, owner.id)
                = (scope_tenant, scope_project, event_payload #>> '{data,ownerId}')
                AND owner_type.visibility = 'project'
        ) THEN event_payload #- '{data,ownerId}' ELSE event_payload END
        WHEN 'work_item.updated' THEN CASE
            WHEN event_payload #> '{data,titleChanged}' = 'true'::jsonb OR visible_fields.ids <> '[]'::jsonb
                THEN jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids)
        END
        ELSE event_payload
    END
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    LEFT JOIN LATERAL (
        SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,fieldIds}') = 'array'
            THEN event_payload #> '{data,fieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
        JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
            = (r.tenant_id, r.project_id, r.type_id, item.field_id #>> '{}')
        WHERE source_type = 'work_item.updated' AND jsonb_typeof(item.field_id) = 'string' AND cardinality(field.read_role_ids) = 0
    ) visible_fields ON source_type = 'work_item.updated'
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, event_payload #>> '{resource,id}')
        AND kind.visibility = 'project' AND event_payload #>> '{resource,type}' = 'work_item'
$$;
