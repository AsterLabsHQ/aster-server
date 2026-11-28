ALTER FUNCTION project_customer_event(text, text, text, jsonb) RENAME TO project_customer_work_item_event;

CREATE FUNCTION project_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN source_type IN ('project.config_published', 'project.space_release_adopted') THEN (
        SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(field.name, config_value.revision))
        FROM project_config_revisions config
        CROSS JOIN LATERAL (SELECT CASE source_type WHEN 'project.config_published' THEN 'revision' ELSE 'projectRevision' END AS name) field
        CROSS JOIN LATERAL (SELECT event_payload #> '{resource,revision}' AS revision) config_value
        WHERE (config.tenant_id, config.project_id) = (scope_tenant, scope_project)
            AND config.revision = CASE WHEN jsonb_typeof(config_value.revision) = 'number'
                AND config_value.revision #>> '{}' ~ '^[1-9][0-9]{0,18}$'
                AND config_value.revision <= '9223372036854775807'::jsonb
                THEN (config_value.revision #>> '{}')::bigint END
            AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
            AND event_payload->'project_id' = to_jsonb(scope_project)
            AND event_payload->'type' = to_jsonb(source_type)
            AND event_payload->'schema_version' = '1'::jsonb
            AND event_payload #> '{resource,type}' = '"project_config"'::jsonb
            AND event_payload #> '{resource,id}' = to_jsonb(scope_project)
            AND (event_payload->'data'->field.name) = config_value.revision
    ) ELSE project_customer_work_item_event(scope_tenant, scope_project, source_type, event_payload) END
$$;
