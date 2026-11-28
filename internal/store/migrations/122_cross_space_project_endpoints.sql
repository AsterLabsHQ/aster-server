ALTER TABLE cross_space_relations
    ADD COLUMN source_project_id text,
    ADD COLUMN source_project_definition_revision bigint,
    ADD COLUMN target_project_id text,
    ADD COLUMN target_project_definition_revision bigint,
    ADD CONSTRAINT cross_space_source_project_pair CHECK (
        (source_project_id IS NULL) = (source_project_definition_revision IS NULL)
        AND (source_project_id IS NULL OR source_template_id IS NULL)
    ),
    ADD CONSTRAINT cross_space_target_project_pair CHECK (
        (target_project_id IS NULL) = (target_project_definition_revision IS NULL)
        AND (target_project_id IS NULL OR target_template_id IS NULL)
    ),
    ADD FOREIGN KEY (tenant_id, source_space_id, source_project_id) REFERENCES projects (tenant_id, space_id, id),
    ADD FOREIGN KEY (tenant_id, target_space_id, target_project_id) REFERENCES projects (tenant_id, space_id, id),
    ADD FOREIGN KEY (tenant_id, source_project_id, source_project_definition_revision)
        REFERENCES project_definition_releases (tenant_id, project_id, revision),
    ADD FOREIGN KEY (tenant_id, target_project_id, target_project_definition_revision)
        REFERENCES project_definition_releases (tenant_id, project_id, revision);

DROP INDEX cross_space_relations_live_name;
CREATE UNIQUE INDEX cross_space_relations_live_name ON cross_space_relations (
    tenant_id, source_space_id, source_project_id, source_template_id, source_type_id,
    target_space_id, target_project_id, target_template_id, target_type_id, name
) NULLS NOT DISTINCT WHERE state <> 'revoked';

CREATE INDEX cross_space_relations_by_source_project ON cross_space_relations (tenant_id, source_project_id)
    WHERE source_project_id IS NOT NULL;
CREATE INDEX cross_space_relations_by_target_project ON cross_space_relations (tenant_id, target_project_id)
    WHERE target_project_id IS NOT NULL;

CREATE FUNCTION cross_space_project_definition_revision(scope_tenant text, scope_space text, scope_project text)
RETURNS bigint LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT config.definition_project_revision FROM projects project
    JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) =
        (project.tenant_id, project.id, project.current_config_revision)
    WHERE (project.tenant_id, project.space_id, project.id) = (scope_tenant, scope_space, scope_project)
$$;

CREATE FUNCTION cross_space_definition_matches_pin(endpoint_project text, endpoint_template text,
    pinned_project text, pinned_project_definition bigint, pinned_template text, pinned_space_release bigint)
RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN endpoint_project IS NOT NULL THEN endpoint_template IS NULL AND pinned_project_definition IS NOT NULL
            AND COALESCE(endpoint_project = pinned_project, false)
        WHEN endpoint_template IS NOT NULL THEN pinned_project_definition IS NULL
            AND COALESCE(endpoint_template = pinned_template, false)
        ELSE pinned_project_definition IS NULL AND pinned_template IS NULL AND pinned_space_release IS NOT NULL
    END
$$;

CREATE FUNCTION cross_space_local_record_has_definition(scope_tenant text, scope_space text,
    scope_project text, scope_record text) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT cross_space_project_definition_revision(scope_tenant, scope_space, scope_project) IS NOT NULL
        AND EXISTS (
            SELECT 1 FROM records item JOIN project_config_revisions pin
                ON (pin.tenant_id, pin.project_id, pin.revision) =
                   (item.tenant_id, item.project_id, COALESCE(item.flow_config_revision, item.config_revision))
            WHERE (item.tenant_id, item.project_id, item.id) = (scope_tenant, scope_project, scope_record)
              AND pin.definition_project_revision IS NOT NULL
        )
$$;

CREATE FUNCTION check_cross_space_link_project_endpoints() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM cross_space_relations definition
        WHERE (definition.tenant_id, definition.id) = (NEW.tenant_id, NEW.relation_id)
          AND ((definition.source_project_id IS NOT NULL AND (definition.source_project_id <> NEW.source_project_id
                OR NOT cross_space_local_record_has_definition(NEW.tenant_id, definition.source_space_id,
                    NEW.source_project_id, NEW.source_record_id)))
            OR (definition.target_project_id IS NOT NULL AND (definition.target_project_id <> NEW.target_project_id
                OR NOT cross_space_local_record_has_definition(NEW.tenant_id, definition.target_space_id,
                    NEW.target_project_id, NEW.target_record_id))))
    ) THEN
        RAISE EXCEPTION 'cross-space link does not match project endpoints' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER cross_space_link_project_endpoints
    BEFORE INSERT OR UPDATE OF tenant_id, relation_id, source_project_id, target_project_id, source_record_id, target_record_id
    ON cross_space_record_links
    FOR EACH ROW EXECUTE FUNCTION check_cross_space_link_project_endpoints();

CREATE OR REPLACE FUNCTION project_cross_space_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
        'relationId', definition.id,
        'sourceProjectId', source.project_id, 'sourceRecordId', source.id,
        'targetProjectId', target.project_id, 'targetRecordId', target.id))
    FROM cross_space_relations definition
    JOIN projects source_project ON (source_project.tenant_id, source_project.space_id, source_project.id) =
        (definition.tenant_id, definition.source_space_id, event_payload #>> '{data,sourceProjectId}')
    JOIN projects target_project ON (target_project.tenant_id, target_project.space_id, target_project.id) =
        (definition.tenant_id, definition.target_space_id, event_payload #>> '{data,targetProjectId}')
    JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
        (source_project.tenant_id, source_project.id, definition.source_type_id, event_payload #>> '{data,sourceRecordId}')
    JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
        (target_project.tenant_id, target_project.id, definition.target_type_id, event_payload #>> '{data,targetRecordId}')
    JOIN project_config_revisions source_config ON (source_config.tenant_id, source_config.project_id, source_config.revision) =
        (source.tenant_id, source.project_id, COALESCE(source.flow_config_revision, source.config_revision))
    JOIN project_config_revisions target_config ON (target_config.tenant_id, target_config.project_id, target_config.revision) =
        (target.tenant_id, target.project_id, COALESCE(target.flow_config_revision, target.config_revision))
    JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id) =
        (source.tenant_id, source.project_id, source.type_id)
    JOIN entity_types target_kind ON (target_kind.tenant_id, target_kind.project_id, target_kind.id) =
        (target.tenant_id, target.project_id, target.type_id)
    WHERE (definition.tenant_id, definition.id) = (scope_tenant, event_payload #>> '{data,relationId}')
      AND definition.state = 'active'
      AND scope_project IN (source_project.id, target_project.id)
      AND source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb AND event_payload->>'schema_version' = '1'
      AND jsonb_typeof(event_payload->'event_id') = 'string'
      AND event_payload->>'event_id' ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND jsonb_typeof(event_payload->'occurred_at') = 'string'
      AND event_payload #> '{resource,type}' = '"cross_space_link"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,id}') = 'string'
      AND event_payload #>> '{resource,id}' ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND NOT (event_payload->'resource' ? 'revision')
      AND event_payload #> '{data,relationId}' = to_jsonb(definition.id)
      AND event_payload #> '{data,sourceProjectId}' = to_jsonb(source.project_id)
      AND event_payload #> '{data,sourceRecordId}' = to_jsonb(source.id)
      AND event_payload #> '{data,targetProjectId}' = to_jsonb(target.project_id)
      AND event_payload #> '{data,targetRecordId}' = to_jsonb(target.id)
      AND source.archived_at IS NULL AND target.archived_at IS NULL
      AND cross_space_definition_matches_pin(definition.source_project_id, definition.source_template_id,
          source_config.project_id, source_config.definition_project_revision, source_config.definition_template_id, source_config.space_release_revision)
      AND cross_space_definition_matches_pin(definition.target_project_id, definition.target_template_id,
          target_config.project_id, target_config.definition_project_revision, target_config.definition_template_id, target_config.space_release_revision)
      AND (definition.source_project_id IS NULL OR cross_space_project_definition_revision(
          definition.tenant_id, definition.source_space_id, definition.source_project_id) IS NOT NULL)
      AND (definition.target_project_id IS NULL OR cross_space_project_definition_revision(
          definition.tenant_id, definition.target_space_id, definition.target_project_id) IS NOT NULL)
      AND (cardinality(definition.source_workflow_ids) = 0 OR source.flow_key = ANY(definition.source_workflow_ids))
      AND (cardinality(definition.target_workflow_ids) = 0 OR target.flow_key = ANY(definition.target_workflow_ids))
      AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
      AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
      AND project_record_audience_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
          source.attributes, source_kind.visibility_rules, NULL)
      AND project_record_audience_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
          target.attributes, target_kind.visibility_rules, NULL)
$$;
