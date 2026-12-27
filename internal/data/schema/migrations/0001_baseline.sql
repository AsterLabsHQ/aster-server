-- PostgreSQL 17 application schema.

DO $$
DECLARE
    extension_schema name;
BEGIN
    SELECT namespace.nspname INTO extension_schema
    FROM pg_catalog.pg_extension extension
    JOIN pg_catalog.pg_namespace namespace ON namespace.oid = extension.extnamespace
    WHERE extension.extname = 'pg_trgm';

    IF extension_schema IS NULL THEN
        CREATE SCHEMA IF NOT EXISTS extensions;
        CREATE EXTENSION pg_trgm WITH SCHEMA extensions;
    ELSIF extension_schema <> 'extensions' THEN
        RAISE EXCEPTION 'pg_trgm must be installed in the extensions schema, found %', extension_schema;
    END IF;
END;
$$;

-- SQL functions can reference tables declared below.
SET LOCAL check_function_bodies = false;

CREATE FUNCTION automation_active_node_dwell_opened_at(snapshot jsonb) RETURNS timestamp with time zone
    LANGUAGE sql STABLE STRICT
    SET search_path TO 'pg_catalog'
    AS $_$
    SELECT CASE WHEN snapshot->>'state' = 'active' AND snapshot->>'invalidatedAt' IS NULL
        AND jsonb_typeof(snapshot->'openedAt') = 'string'
        AND (snapshot->>'openedAt') COLLATE "C" ~
            '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$'
        AND pg_input_is_valid(snapshot->>'openedAt', 'pg_catalog.timestamptz')
        THEN (snapshot->>'openedAt')::timestamptz END;
$_$;

CREATE FUNCTION automation_collection_occurrence(schedule jsonb, active_since timestamp with time zone, observed_at timestamp with time zone, last_date date, upcoming boolean) RETURNS TABLE(local_date date, scheduled_for timestamp with time zone)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'pg_catalog'
    AS $$
DECLARE
    frequency text := schedule->>'frequency';
    period integer := (schedule->>'every')::integer;
    starts_on date := (schedule->>'startDate')::date;
    ends_on date := COALESCE((schedule->>'endDate')::date, DATE '9999-12-31');
    at_time time := (schedule->>'localTime')::time;
    zone_name text := schedule->>'timeZone';
    month_day integer := (schedule->>'monthDay')::integer;
    anchor_day date;
    earliest date;
    latest date;
    first_period integer;
    last_period integer;
    offset_index integer;
    direction integer;
    remaining integer;
    anchor_month integer;
    offset_month integer;
    month_start date;
    month_end date;
    candidate_date date;
    candidate_instant timestamptz;
BEGIN
    IF active_since IS NULL OR observed_at IS NULL THEN
        RETURN;
    END IF;

    -- Include adjacent civil dates around UTC boundaries, then compare the
    -- resolved instants. PostgreSQL applies the configured zone's DST rules.
    earliest := GREATEST(starts_on, last_date + 1,
        (active_since AT TIME ZONE zone_name)::date - 1,
        CASE WHEN upcoming THEN (observed_at AT TIME ZONE zone_name)::date - 1 END);
    latest := LEAST(ends_on, CASE WHEN NOT upcoming THEN (observed_at AT TIME ZONE zone_name)::date + 1 END);
    IF earliest > latest THEN
        RETURN;
    END IF;

    IF frequency = 'month' THEN
        anchor_month := EXTRACT(YEAR FROM starts_on)::integer * 12 + EXTRACT(MONTH FROM starts_on)::integer - 1;
        first_period := (EXTRACT(YEAR FROM earliest)::integer * 12 + EXTRACT(MONTH FROM earliest)::integer
            - 1 - anchor_month + period - 1) / period;
        last_period := (EXTRACT(YEAR FROM latest)::integer * 12 + EXTRACT(MONTH FROM latest)::integer
            - 1 - anchor_month) / period;
        -- Month lengths repeat over 4,800 Gregorian months. Check at most
        -- one full cycle plus the possibly clipped boundary periods.
        remaining := 4800 / gcd(4800, period) + 2;
    ELSE
        anchor_day := starts_on;
        IF frequency = 'week' THEN
            anchor_day := starts_on + (schedule->>'weekday')::integer - EXTRACT(ISODOW FROM starts_on)::integer;
            period := period * 7;
        END IF;
        first_period := GREATEST(0, ceil((earliest - anchor_day)::numeric / period)::integer);
        last_period := floor((latest - anchor_day)::numeric / period)::integer;
        -- A daily/weekly candidate can miss only the adjacent boundary days.
        remaining := 4;
    END IF;

    offset_index := CASE WHEN upcoming THEN first_period ELSE last_period END;
    direction := CASE WHEN upcoming THEN 1 ELSE -1 END;
    WHILE offset_index BETWEEN first_period AND last_period AND remaining > 0 LOOP
        IF frequency = 'month' THEN
            offset_month := anchor_month + offset_index * period;
            month_start := make_date(offset_month / 12, offset_month % 12 + 1, 1);
            month_end := (month_start + INTERVAL '1 month')::date - 1;
            candidate_date := CASE WHEN month_day = -1 THEN month_end
                WHEN month_start + month_day - 1 <= month_end THEN month_start + month_day - 1 END;
        ELSE
            candidate_date := anchor_day + offset_index * period;
        END IF;

        IF candidate_date BETWEEN earliest AND latest THEN
            candidate_instant := (candidate_date + at_time) AT TIME ZONE zone_name;
            IF candidate_instant >= GREATEST(active_since, TIMESTAMPTZ '0001-01-01 00:00:00+00')
                AND candidate_instant < TIMESTAMPTZ '10000-01-01 00:00:00+00'
                AND (CASE WHEN upcoming THEN candidate_instant >= observed_at ELSE candidate_instant <= observed_at END) THEN
                RETURN QUERY SELECT candidate_date, candidate_instant;
                RETURN;
            END IF;
        END IF;

        offset_index := offset_index + direction;
        remaining := remaining - 1;
    END LOOP;
END;
$$;

CREATE FUNCTION automation_extract_iso_date_attributes(attributes jsonb) RETURNS TABLE(field_id text, value_date date)
    LANGUAGE sql STABLE STRICT
    SET search_path TO 'pg_catalog'
    AS $_$
    SELECT parsed.key, parsed.value_date
    FROM (
        SELECT entry.key, CASE
            WHEN jsonb_typeof(entry.value) = 'string'
                AND (entry.value #>> '{}') COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
                AND pg_input_is_valid(entry.value #>> '{}', 'pg_catalog.date')
            THEN (entry.value #>> '{}')::date
        END AS value_date
        FROM jsonb_each(attributes) entry
        WHERE entry.key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
    ) parsed
    WHERE parsed.value_date IS NOT NULL;
$_$;

CREATE FUNCTION automation_extract_node_plan_dates(node_schedules jsonb) RETURNS TABLE(node_id text, start_date date, due_date date)
    LANGUAGE sql STABLE STRICT
    BEGIN ATOMIC
 WITH latest_node AS (
          SELECT DISTINCT ON ((entry.node ->> 'nodeId'::text)) (entry.node ->> 'nodeId'::text) AS node_id,
             (entry.node -> 'schedule'::text) AS schedule
            FROM jsonb_array_elements(automation_extract_node_plan_dates.node_schedules) WITH ORDINALITY entry(node, "position")
           WHERE ((jsonb_typeof((entry.node -> 'nodeId'::text)) = 'string'::text) AND (((entry.node ->> 'nodeId'::text) COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text))
           ORDER BY (entry.node ->> 'nodeId'::text), entry."position" DESC
         )
  SELECT latest.node_id,
     dates.start_date,
     dates.due_date
    FROM (latest_node latest
      CROSS JOIN LATERAL ( SELECT max(automation_extract_iso_date_attributes.value_date) FILTER (WHERE (automation_extract_iso_date_attributes.field_id = 'startDate'::text)) AS start_date,
             max(automation_extract_iso_date_attributes.value_date) FILTER (WHERE (automation_extract_iso_date_attributes.field_id = 'dueDate'::text)) AS due_date
            FROM automation_extract_iso_date_attributes(
                 CASE
                     WHEN (jsonb_typeof(latest.schedule) = 'object'::text) THEN latest.schedule
                     ELSE NULL::jsonb
                 END) automation_extract_iso_date_attributes(field_id, value_date)) dates)
   WHERE ((jsonb_typeof(latest.schedule) = 'object'::text) AND ((NOT (latest.schedule ? 'startDate'::text)) OR ((latest.schedule -> 'startDate'::text) = '""'::jsonb) OR (dates.start_date IS NOT NULL)) AND ((NOT (latest.schedule ? 'dueDate'::text)) OR ((latest.schedule -> 'dueDate'::text) = '""'::jsonb) OR (dates.due_date IS NOT NULL)) AND ((dates.start_date IS NOT NULL) OR (dates.due_date IS NOT NULL)) AND ((dates.start_date IS NULL) OR (dates.due_date IS NULL) OR (dates.start_date <= dates.due_date)));
END;

CREATE FUNCTION capture_cross_space_event_authorizations(scope_tenant text, outbox_event_id text, source_project text, target_project text) RETURNS void
    LANGUAGE sql STRICT
    AS $$
    WITH captured AS (
        UPDATE event_outbox o SET cross_space_authorizations_captured = true
        WHERE (o.tenant_id, o.event_id) = (scope_tenant, outbox_event_id)
          AND o.project_id IN (source_project, target_project) AND source_project <> target_project
          AND o.event_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
          AND o.customer_visible AND NOT o.cross_space_authorizations_captured
          AND o.customer_payload->'event_id' = to_jsonb(o.event_id)
          AND o.customer_payload #> '{data,sourceProjectId}' = to_jsonb(source_project)
          AND o.customer_payload #> '{data,targetProjectId}' = to_jsonb(target_project)
        RETURNING o.tenant_id, o.event_id
    )
    INSERT INTO cross_space_event_authorizations (event_id, installation_id, source_authorization_id, target_authorization_id)
    SELECT captured.event_id, source_grant.installation_id, source_grant.authorization_id, target_grant.authorization_id
    FROM captured
    JOIN application_project_grants source_grant ON (source_grant.tenant_id, source_grant.project_id) = (captured.tenant_id, source_project)
    JOIN application_project_grants target_grant ON (target_grant.tenant_id, target_grant.installation_id, target_grant.project_id) =
        (source_grant.tenant_id, source_grant.installation_id, target_project)
    JOIN application_installations installation ON (installation.tenant_id, installation.id) =
        (source_grant.tenant_id, source_grant.installation_id)
    WHERE installation.revoked_at IS NULL AND 'events:read' = ANY(installation.authorized_scopes)
$$;

CREATE FUNCTION check_cross_space_link_project_endpoints() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM cross_space_relations definition
        WHERE (definition.tenant_id, definition.id) = (NEW.tenant_id, NEW.relation_id)
          AND (definition.source_project_id <> NEW.source_project_id OR definition.target_project_id <> NEW.target_project_id)
    ) THEN
        RAISE EXCEPTION 'cross-space link does not match project endpoints' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION cross_space_candidate_field_condition_result(condition jsonb, record_tenant text, record_project text, record_type text, record_values jsonb) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$
    SELECT COALESCE(CASE
        WHEN def.kind = 'text' AND jsonb_typeof(record_values->def.id) = 'string' THEN
            CASE condition->>'operator'
                WHEN 'eq' THEN (record_values->>def.id) = (condition->>'value')
                ELSE strpos(lower(record_values->>def.id), lower(condition->>'value')) > 0
            END
        WHEN def.kind = 'select' AND jsonb_typeof(record_values->def.id) = 'string' THEN
            (record_values->>def.id) = (condition->>'value')
        WHEN def.kind = 'multi_select' AND jsonb_typeof(record_values->def.id) = 'array' THEN
            (record_values->def.id) ? (condition->>'value')
        ELSE false
    END, false)
    FROM field_defs def
    WHERE (def.tenant_id, def.project_id, def.type_id, def.id) =
        (record_tenant, record_project, record_type, condition->>'fieldId')
      AND def.kind = (condition->>'kind')
      AND project_public_field_allows(def.read_role_ids, def.read_group_ids)
      AND (
          (def.kind = 'text' AND condition->>'operator' IN ('eq', 'contains')
              AND NULLIF(btrim(condition->>'value'), '') IS NOT NULL)
          OR ((def.kind, condition->>'operator') IN (('select', 'eq'), ('multi_select', 'contains'))
              AND EXISTS (
                  SELECT 1 FROM field_options opt
                  WHERE (opt.tenant_id, opt.project_id, opt.type_id, opt.field_id, opt.id) =
                      (def.tenant_id, def.project_id, def.type_id, def.id, condition->>'value')
              ))
      )
$$;

CREATE FUNCTION cross_space_candidate_path_mediators(path_tenant text, hop_id text, endpoint_project text, endpoint_record uuid, endpoint_space text, endpoint_type text, endpoint_workflow text, draft_links jsonb, fresh_endpoint boolean) RETURNS TABLE(mediator_project_id text, mediator_record_id uuid)
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$
    WITH direction AS (
        SELECT true AS outbound, rel.target_space_id AS space_id, rel.target_type_id AS type_id,
            rel.target_project_id AS project_id, rel.target_workflow_ids AS workflow_ids
        FROM cross_space_relations rel
        WHERE (rel.tenant_id, rel.id, rel.source_space_id, rel.source_project_id, rel.source_type_id) =
            (path_tenant, hop_id, endpoint_space, endpoint_project, endpoint_type)
          AND rel.state = 'active'
          AND (cardinality(rel.source_workflow_ids) = 0 OR endpoint_workflow = ANY(rel.source_workflow_ids))
        UNION ALL
        SELECT false, rel.source_space_id, rel.source_type_id,
            rel.source_project_id, rel.source_workflow_ids
        FROM cross_space_relations rel
        WHERE (rel.tenant_id, rel.id, rel.target_space_id, rel.target_project_id, rel.target_type_id) =
            (path_tenant, hop_id, endpoint_space, endpoint_project, endpoint_type)
          AND rel.state = 'active'
          AND (cardinality(rel.target_workflow_ids) = 0 OR endpoint_workflow = ANY(rel.target_workflow_ids))
    )
    SELECT mediator.project_id, mediator.id
    FROM direction
    CROSS JOIN LATERAL (
        SELECT edge.target_project_id, edge.target_record_id
        FROM cross_space_record_links edge
        WHERE direction.outbound AND endpoint_record IS NOT NULL
          AND (edge.tenant_id, edge.relation_id, edge.source_project_id, edge.source_record_id) =
              (path_tenant, hop_id, endpoint_project, endpoint_record)
        UNION ALL
        SELECT edge.source_project_id, edge.source_record_id
        FROM cross_space_record_links edge
        WHERE NOT direction.outbound AND endpoint_record IS NOT NULL
          AND (edge.tenant_id, edge.relation_id, edge.target_project_id, edge.target_record_id) =
              (path_tenant, hop_id, endpoint_project, endpoint_record)
        UNION ALL
        SELECT item->>'projectId', parse_work_item_uuid(item->>'recordId')
        FROM jsonb_array_elements(COALESCE(draft_links->hop_id, '[]'::jsonb)) AS submitted(item)
        WHERE endpoint_record IS NULL
    ) AS endpoint(project_id, record_id)
    JOIN records mediator ON (mediator.tenant_id, mediator.project_id, mediator.id, mediator.type_id) =
        (path_tenant, endpoint.project_id, endpoint.record_id, direction.type_id)
    JOIN projects project ON (project.tenant_id, project.id, project.space_id) =
        (mediator.tenant_id, mediator.project_id, direction.space_id) AND project.id = direction.project_id
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) =
        (mediator.tenant_id, mediator.project_id, mediator.type_id)
    WHERE mediator.archived_at IS NULL AND mediator.deleted_at IS NULL AND NOT kind.disabled
      AND (cardinality(direction.workflow_ids) = 0 OR mediator.flow_key = ANY(direction.workflow_ids))
      -- An unchecked path-dependent edge cannot establish another fresh edge.
      AND (NOT fresh_endpoint OR NOT EXISTS (
          SELECT 1 FROM project_cross_space_field_bindings binding
          WHERE binding.tenant_id = path_tenant AND binding.relation_id = hop_id AND binding.candidate_scope ? 'sharedPath'
            AND ((binding.project_id, binding.type_id) = (endpoint_project, endpoint_type)
              OR (binding.project_id, binding.type_id) = (mediator.project_id, mediator.type_id))
      ))
$$;

CREATE FUNCTION cross_space_candidate_scope_allows(scope jsonb, source_line text, target_status text, target_title text) RETURNS boolean
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT NOT EXISTS (
        SELECT 1
        FROM (
            SELECT scope AS clause WHERE scope IS NOT NULL
            UNION ALL
            SELECT rule AS clause
            FROM jsonb_array_elements(COALESCE(scope->'byBusinessLine', '[]'::jsonb)) AS rules(rule)
            WHERE rule->>'businessLineId' = source_line
        ) AS applicable
        WHERE COALESCE(applicable.clause->'excludeStatuses' ? target_status, false)
           OR (NULLIF(applicable.clause->>'titleContains', '') IS NOT NULL
               AND strpos(lower(COALESCE(target_title, '')), lower(applicable.clause->>'titleContains')) = 0)
    )
$$;

CREATE FUNCTION cross_space_candidate_scope_allows(scope jsonb, source_line text, target_status text, target_title text, target_tenant text, target_project text, target_type text, target_values jsonb) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$
    SELECT scope IS NULL OR (
        cross_space_candidate_scope_allows(scope, source_line, target_status, target_title)
        AND NOT EXISTS (
            SELECT 1
            FROM (
                SELECT scope AS clause
                UNION ALL
                SELECT rule AS clause
                FROM jsonb_array_elements(COALESCE(scope->'byBusinessLine', '[]'::jsonb)) AS rules(rule)
                WHERE rule->>'businessLineId' = source_line
            ) AS applicable
            CROSS JOIN LATERAL jsonb_array_elements(COALESCE(applicable.clause->'fieldConditions', '[]'::jsonb)) AS conditions(condition)
            WHERE cross_space_candidate_field_condition_result(condition, target_tenant, target_project, target_type, target_values)
                IS DISTINCT FROM true
        )
    )
$$;

CREATE FUNCTION cross_space_candidate_scope_allows(scope jsonb, source_line text, target_status text, target_title text, tenant text, target_project text, target_type text, target_values jsonb, source_project text, source_type text, source_values jsonb) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$
    SELECT scope IS NULL OR (
        cross_space_candidate_scope_allows(scope, source_line, target_status, target_title,
            tenant, target_project, target_type, target_values)
        AND NOT EXISTS (
            SELECT 1
            FROM jsonb_array_elements(COALESCE(scope->'bySourceField', '[]'::jsonb)) AS rules(rule)
            CROSS JOIN LATERAL (
                -- Invalid metadata (-1) takes precedence over a valid non-match (0).
                SELECT COALESCE(MIN(CASE cross_space_candidate_field_condition_result(
                    condition, tenant, source_project, source_type, source_values)
                    WHEN true THEN 1 WHEN false THEN 0 ELSE -1 END), -1) AS match_state
                FROM jsonb_array_elements(COALESCE(rule->'when', '[]'::jsonb)) AS conditions(condition)
            ) AS source_rule
            WHERE source_rule.match_state < 0 OR (
                source_rule.match_state = 1 AND NOT cross_space_candidate_scope_allows(rule, source_line,
                    target_status, target_title, tenant, target_project, target_type, target_values)
            )
        )
    )
$$;

CREATE FUNCTION customer_event_project_scopes_active(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS boolean
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT NOT EXISTS (
        SELECT 1 FROM projects project
        JOIN spaces space ON (space.tenant_id, space.id) = (project.tenant_id, project.space_id)
        WHERE project.tenant_id = scope_tenant AND (project.deleted_at IS NOT NULL OR space.deleted_at IS NOT NULL)
          AND (project.id = scope_project OR (
              source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
              AND project.id IN (event_payload #>> '{data,sourceProjectId}', event_payload #>> '{data,targetProjectId}')
          ))
    )
$$;

CREATE FUNCTION enqueue_cross_project_node_start_jobs(source_tenant text, source_project text, source_record uuid, source_node text) RETURNS void
    LANGUAGE sql
    AS $$
    INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
    SELECT DISTINCT source_tenant, dependency.target_project_id, dependency.target_record_id
    FROM cross_project_plan_dependencies dependency
    JOIN records origin ON (origin.tenant_id, origin.project_id, origin.id)
        = (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id)
    JOIN records target ON (target.tenant_id, target.project_id, target.id)
        = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
    WHERE origin.deleted_at IS NULL AND target.deleted_at IS NULL
      AND target.terminated_at IS NULL AND target.frozen_at IS NULL
      AND (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id, dependency.predecessor_node_id)
        = (source_tenant, source_project, source_record, source_node)
        AND ((dependency.kind = 'finish_to_start' AND dependency.target_node_id <> '') OR EXISTS (
            SELECT 1 FROM records receiver
            JOIN project_record_flows pin ON (pin.tenant_id, pin.project_id, pin.config_revision, pin.type_id, pin.flow_key)
                = (receiver.tenant_id, receiver.project_id, receiver.flow_config_revision, receiver.type_id, receiver.flow_key)
            CROSS JOIN LATERAL jsonb_array_elements(pin.snapshot#>'{nodeFlow,nodes}') node(item)
            WHERE (receiver.tenant_id, receiver.project_id, receiver.id)
                = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
                AND receiver.archived_at IS NULL AND receiver.terminated_at IS NULL AND receiver.frozen_at IS NULL
                AND (dependency.target_node_id = '' OR node.item->>'id' = dependency.target_node_id)
                AND node.item->>'autoCompleteOnDeliverables' = 'true'
        ));
$$;

CREATE FUNCTION parse_work_item_uuid(value text) RETURNS uuid
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $_$
    SELECT CASE WHEN value COLLATE pg_catalog."C"
        ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
        THEN value::uuid END
$_$;

CREATE FUNCTION permission_group_space_allows(scope_tenant text, group_space text, scope_project text, scope_space text, viewer text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT group_space IS NULL OR EXISTS (
        SELECT 1 FROM space_effective_members m
        WHERE (m.tenant_id, m.space_id, m.member_id) = (scope_tenant, group_space, NULLIF(viewer, ''))
            AND ((scope_project IS NULL AND scope_space = group_space)
                OR (scope_space IS NULL AND EXISTS (
                    SELECT 1 FROM projects p
                    WHERE (p.tenant_id, p.id, p.space_id) = (scope_tenant, scope_project, group_space)
                )))
    )
$$;

CREATE FUNCTION preserve_panorama_view_scope() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.settings->'scope' IS DISTINCT FROM NEW.settings->'scope' THEN
        RAISE EXCEPTION 'panorama view scope is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION preserve_project_view_scope() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.settings->'scope' IS DISTINCT FROM NEW.settings->'scope'
        OR (OLD.settings->>'scope' = 'fixed' AND OLD.settings->'typeId' IS DISTINCT FROM NEW.settings->'typeId') THEN
        RAISE EXCEPTION 'project view scope and fixed view type are immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION project_configuration_audit_allows(event_type text, resource_type text) RETURNS boolean
    LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog'
    AS $$
BEGIN
    RETURN (event_type, resource_type) IN (
        ('project.created', 'project'),
        ('project.settings_updated', 'project_settings'),
        ('project.deleted', 'project_lifecycle'),
        ('project.restored', 'project_lifecycle'),
        ('project.config_published', 'project_config'),
        ('project.definition_draft_restored', 'project_definition_draft'),
        ('project.template_created', 'project_template'),
        ('project.type_reuse_created', 'work_item_type_reuse'),
        ('project.type_reuse_approved', 'work_item_type_reuse'),
        ('project.type_reuse_synced', 'work_item_type_reuse'),
        ('project.type_reuse_blocked', 'work_item_type_reuse'),
        ('project.type_reuse_detached', 'work_item_type_reuse'),
        ('project.member_added', 'project_member'),
        ('project.member_role_changed', 'project_member'),
        ('project.member_removed', 'project_member'),
        ('project.role_default_bindings_updated', 'project_role_default_bindings'),
        ('project.cross_space_field_bindings_updated', 'project_cross_space_field_bindings'),
        ('project.cross_space_relation_proposed', 'cross_space_relation'),
        ('project.cross_space_relation_accepted', 'cross_space_relation'),
        ('project.cross_space_relation_revoked', 'cross_space_relation'),
        ('project.cross_space_sync_grant_updated', 'cross_space_sync_grant'),
        ('project.cross_space_sync_rule_updated', 'cross_space_sync_rule'),
        ('project.cross_space_flow_grant_updated', 'cross_space_flow_grant'),
        ('project.cross_space_flow_rules_updated', 'cross_space_flow_rule'),
        ('project.cross_space_node_sync_grant_updated', 'cross_space_node_sync_grant'),
        ('project.cross_space_node_sync_rules_updated', 'cross_space_node_sync_rule'),
        ('project.cross_project_date_rule_bindings_updated', 'project'),
        ('project.view_created', 'project_view'),
        ('project.view_updated', 'project_view'),
        ('project.view_deleted', 'project_view'),
        ('project.view_restored', 'project_view'),
        ('project.metric_chart_created', 'metric_chart'),
        ('project.metric_chart_updated', 'metric_chart'),
        ('project.metric_chart_deleted', 'metric_chart'),
        ('project.metric_chart_restored', 'metric_chart'),
        ('project.metric_board_created', 'metric_board'),
        ('project.metric_board_updated', 'metric_board'),
        ('project.metric_board_access_updated', 'metric_board'),
        ('project.metric_board_deleted', 'metric_board'),
        ('project.metric_board_restored', 'metric_board'),
        ('automation.template_activated', 'automation_rule'),
        ('automation.rule_created', 'automation_rule'),
        ('automation.rule_updated', 'automation_rule'),
        ('automation.rule_paused', 'automation_rule'),
        ('automation.rule_deleted', 'automation_rule')
    );
END;
$$;

CREATE FUNCTION project_public_record_type_allows(type_visibility text, type_read_group_ids text[]) RETURNS boolean
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT COALESCE(type_visibility = 'project' AND cardinality(type_read_group_ids) = 0, false)
$$;

CREATE FUNCTION project_public_record_allows(scope_tenant text, scope_project text, scope_record_id uuid, creator text, attributes jsonb, type_visibility text, type_read_group_ids text[], audience_rules jsonb) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT COALESCE(project_public_record_type_allows(type_visibility, type_read_group_ids)
        AND project_record_audience_allows(scope_tenant, scope_project, scope_record_id, creator, attributes, audience_rules, NULL),
        false)
$$;

CREATE FUNCTION project_public_field_allows(read_role_ids text[], read_group_ids text[]) RETURNS boolean
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT COALESCE(cardinality(read_role_ids) = 0 AND cardinality(read_group_ids) = 0, false)
$$;

CREATE FUNCTION project_cross_space_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $_$
    SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
        'relationId', definition.id,
        'sourceProjectId', source.project_id, 'sourceRecordId', source.id,
        'targetProjectId', target.project_id, 'targetRecordId', target.id))
    FROM cross_space_relations definition
    JOIN projects source_project ON (source_project.tenant_id, source_project.space_id, source_project.id) =
        (definition.tenant_id, definition.source_space_id, definition.source_project_id)
    JOIN projects target_project ON (target_project.tenant_id, target_project.space_id, target_project.id) =
        (definition.tenant_id, definition.target_space_id, definition.target_project_id)
    JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
        (source_project.tenant_id, source_project.id, definition.source_type_id, parse_work_item_uuid(event_payload #>> '{data,sourceRecordId}'))
    JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
        (target_project.tenant_id, target_project.id, definition.target_type_id, parse_work_item_uuid(event_payload #>> '{data,targetRecordId}'))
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
      AND source.deleted_at IS NULL AND target.deleted_at IS NULL
      AND (cardinality(definition.source_workflow_ids) = 0 OR source.flow_key = ANY(definition.source_workflow_ids))
      AND (cardinality(definition.target_workflow_ids) = 0 OR target.flow_key = ANY(definition.target_workflow_ids))
      AND project_public_record_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
          source.attributes, source_kind.visibility, source_kind.read_group_ids, source_kind.visibility_rules)
      AND project_public_record_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
          target.attributes, target_kind.visibility, target_kind.read_group_ids, target_kind.visibility_rules)
$_$;

CREATE FUNCTION project_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT CASE WHEN source_type IN ('work_item.deleted', 'work_item.recovered')
        THEN project_customer_record_recycle_event(scope_tenant, scope_project, source_type, event_payload, false)
        WHEN source_type IN ('work_item.review_element_trimmed', 'work_item.review_element_added')
        THEN project_customer_review_element_event(scope_tenant, scope_project, source_type, event_payload)
        WHEN source_type = 'work_item.review_issue_raised'
        THEN project_customer_review_issue_event(scope_tenant, scope_project, event_payload)
        WHEN source_type = 'work_item.import_completed'
        THEN project_customer_record_import_event(scope_tenant, scope_project, event_payload)
        WHEN source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
        THEN project_cross_space_customer_event(scope_tenant, scope_project, source_type, event_payload)
        ELSE project_customer_single_project_event(scope_tenant, scope_project, source_type, event_payload) END
$$;

CREATE FUNCTION project_customer_non_link_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $_$
    SELECT CASE WHEN source_type = 'project.config_published' THEN (
        SELECT jsonb_set(event_payload, '{data}', jsonb_build_object('revision', config_value.revision))
        FROM project_config_revisions config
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
            AND (event_payload->'data'->'revision') = config_value.revision
    ) ELSE project_customer_work_item_event(scope_tenant, scope_project, source_type, event_payload) END
$_$;

CREATE FUNCTION project_customer_record_recycle_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb, capturing boolean) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT event_payload
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
      AND (source_type = 'work_item.deleted' OR (source_type = 'work_item.recovered' AND r.deleted_at IS NULL))
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"work_item"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,revision}') = 'number'
      AND event_payload #> '{resource,revision}' BETWEEN '1'::jsonb AND to_jsonb(r.revision)
      AND (NOT capturing OR (event_payload #> '{resource,revision}' = to_jsonb(r.revision)
        AND CASE source_type
            WHEN 'work_item.deleted' THEN r.deleted_at = (event_payload #>> '{data,deletedAt}')::timestamptz
            WHEN 'work_item.recovered' THEN r.recovered_revision = r.revision
            ELSE false
        END))
      AND project_public_record_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id,
          r.attributes, kind.visibility, kind.read_group_ids, kind.visibility_rules)
$$;

CREATE FUNCTION project_customer_review_element_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT event_payload
    FROM records source
    JOIN record_plan_generated_deliverables binding ON (binding.tenant_id, binding.project_id, binding.source_id)
        = (source.tenant_id, source.project_id, source.id)
    JOIN records child ON (child.tenant_id, child.project_id, child.id)
        = (binding.tenant_id, binding.project_id, binding.deliverable_id)
    JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id)
        = (source.tenant_id, source.project_id, source.type_id)
    JOIN entity_types child_kind ON (child_kind.tenant_id, child_kind.project_id, child_kind.id)
        = (child.tenant_id, child.project_id, child.type_id)
    JOIN project_record_flows origin ON (origin.tenant_id, origin.project_id, origin.type_id, origin.flow_key, origin.config_revision)
        = (source.tenant_id, source.project_id, source.type_id, binding.source_workflow_id, binding.source_config_revision)
    JOIN project_record_flows current_flow ON (current_flow.tenant_id, current_flow.project_id, current_flow.type_id, current_flow.flow_key, current_flow.config_revision)
        = (source.tenant_id, source.project_id, source.type_id, source.flow_key, source.flow_config_revision)
    WHERE (source.tenant_id, source.project_id, source.id)
        = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
      AND child.id = parse_work_item_uuid(event_payload #>> '{data,deliverableId}')
      AND binding.element_key <> '' AND binding.source_node_id <> ''
      AND (source_type = 'work_item.review_element_trimmed' OR child.deleted_at IS NULL)
      AND source.deleted_at IS NULL
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"work_item"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,revision}') = 'number'
      AND event_payload #> '{resource,revision}' BETWEEN '1'::jsonb AND to_jsonb(source.revision)
      AND event_payload->'data' = jsonb_build_object(
            'workflowId', binding.source_workflow_id, 'nodeId', binding.source_node_id, 'deliverableId', child.id)
      AND project_public_record_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
            source.attributes, source_kind.visibility, source_kind.read_group_ids, source_kind.visibility_rules)
      AND project_public_record_allows(child.tenant_id, child.project_id, child.id, child.created_by_member_id,
            child.attributes, child_kind.visibility, child_kind.read_group_ids, child_kind.visibility_rules)
      AND EXISTS (SELECT 1 FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
            WHERE item->>'id' = binding.source_node_id AND item->'restricted' IS DISTINCT FROM 'true'::jsonb)
      AND current_flow.flow_key = binding.source_workflow_id
      AND EXISTS (SELECT 1 FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
            WHERE item->>'id' = binding.source_node_id AND item->'restricted' IS DISTINCT FROM 'true'::jsonb)
$$;

CREATE FUNCTION project_customer_review_issue_event(scope_tenant text, scope_project text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT event_payload
    FROM record_review_issues binding
    JOIN records source ON (source.tenant_id, source.project_id, source.id)
        = (binding.tenant_id, binding.project_id, binding.source_record_id)
    JOIN records issue ON (issue.tenant_id, issue.project_id, issue.id)
        = (binding.tenant_id, binding.project_id, binding.issue_record_id)
    JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id)
        = (source.tenant_id, source.project_id, source.type_id)
    JOIN entity_types issue_kind ON (issue_kind.tenant_id, issue_kind.project_id, issue_kind.id)
        = (issue.tenant_id, issue.project_id, issue.type_id)
    JOIN project_record_flows origin ON (origin.tenant_id, origin.project_id, origin.type_id, origin.flow_key, origin.config_revision)
        = (source.tenant_id, source.project_id, source.type_id, binding.source_workflow_id, binding.source_flow_config_revision)
    JOIN project_record_flows current_flow ON (current_flow.tenant_id, current_flow.project_id, current_flow.type_id, current_flow.flow_key, current_flow.config_revision)
        = (source.tenant_id, source.project_id, source.type_id, source.flow_key, source.flow_config_revision)
    WHERE (binding.tenant_id, binding.project_id, binding.issue_record_id, binding.source_record_id) =
        (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{data,issueRecordId}'),
            parse_work_item_uuid(event_payload #>> '{resource,id}'))
      AND source.deleted_at IS NULL AND issue.deleted_at IS NULL
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = '"work_item.review_issue_raised"'::jsonb
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"work_item"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,revision}') = 'number'
      AND event_payload #> '{resource,revision}' BETWEEN '1'::jsonb AND to_jsonb(source.revision)
      AND event_payload->'data' = jsonb_build_object(
        'workflowId', binding.source_workflow_id, 'nodeId', binding.source_node_id, 'issueRecordId', issue.id)
      AND project_public_record_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
        source.attributes, source_kind.visibility, source_kind.read_group_ids, source_kind.visibility_rules)
      AND project_public_record_allows(issue.tenant_id, issue.project_id, issue.id, issue.created_by_member_id,
        issue.attributes, issue_kind.visibility, issue_kind.read_group_ids, issue_kind.visibility_rules)
      AND EXISTS (SELECT 1 FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
        WHERE item->>'id' = binding.source_node_id AND item->'restricted' IS DISTINCT FROM 'true'::jsonb)
      AND current_flow.flow_key = binding.source_workflow_id
      AND EXISTS (SELECT 1 FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
        WHERE item->>'id' = binding.source_node_id AND item->'restricted' IS DISTINCT FROM 'true'::jsonb)
$$;

CREATE FUNCTION project_customer_record_import_event(scope_tenant text, scope_project text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT event_payload
    FROM record_import_sessions s
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (s.tenant_id, s.project_id, s.type_id)
    WHERE (s.tenant_id, s.project_id, s.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = '"work_item.import_completed"'::jsonb
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"record_import"'::jsonb
      AND event_payload->'data' = jsonb_build_object(
          'importId', s.id::text,
          'mode', s.mode,
          'typeId', s.type_id,
          'status', s.status,
          'totalRows', s.total_rows,
          'createdRows', s.created_rows,
          'updatedRows', s.updated_rows,
          'unchangedRows', s.unchanged_rows,
          'failedRows', s.failed_rows,
          'skippedRows', s.skipped_rows)
      AND project_public_record_type_allows(kind.visibility, kind.read_group_ids)
$$;

CREATE FUNCTION project_customer_single_project_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT CASE WHEN source_type IN ('work_item.linked', 'work_item.unlinked') THEN (
        SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
            'relationId', definition.id, 'sourceId', source.id, 'targetId', target.id))
        FROM relation_defs definition
        JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
            (definition.tenant_id, definition.project_id, definition.source_type_id, parse_work_item_uuid(event_payload #>> '{data,sourceId}'))
        JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
            (definition.tenant_id, definition.project_id, definition.target_type_id, parse_work_item_uuid(event_payload #>> '{data,targetId}'))
        JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id) =
            (source.tenant_id, source.project_id, source.type_id)
        JOIN entity_types target_kind ON (target_kind.tenant_id, target_kind.project_id, target_kind.id) =
            (target.tenant_id, target.project_id, target.type_id)
        WHERE (definition.tenant_id, definition.project_id, definition.id) =
            (scope_tenant, scope_project, event_payload #>> '{data,relationId}')
            AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
            AND event_payload->'project_id' = to_jsonb(scope_project)
            AND event_payload->'type' = to_jsonb(source_type)
            AND event_payload->'schema_version' = '1'::jsonb AND event_payload->>'schema_version' = '1'
            AND event_payload #> '{resource,type}' = '"record_link"'::jsonb
            AND event_payload #> '{data,relationId}' = to_jsonb(definition.id)
            AND event_payload #> '{data,sourceId}' = to_jsonb(source.id)
            AND event_payload #> '{data,targetId}' = to_jsonb(target.id)
            AND source.id <> target.id AND source.archived_at IS NULL AND target.archived_at IS NULL
            AND source.deleted_at IS NULL AND target.deleted_at IS NULL
            AND project_public_record_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
                source.attributes, source_kind.visibility, source_kind.read_group_ids, source_kind.visibility_rules)
            AND project_public_record_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
                target.attributes, target_kind.visibility, target_kind.read_group_ids, target_kind.visibility_rules)
            AND (definition.target_field_id IS NULL OR EXISTS (SELECT 1 FROM field_defs field
                    WHERE (field.tenant_id, field.project_id, field.type_id, field.id) =
                        (target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
                        AND project_public_field_allows(field.read_role_ids, field.read_group_ids)))
    ) ELSE project_customer_non_link_event(scope_tenant, scope_project, source_type, event_payload) END
$$;

CREATE FUNCTION project_customer_work_item_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE plpgsql STABLE STRICT
    AS $$
BEGIN
    RETURN (
        SELECT CASE source_type
            WHEN 'work_item.created' THEN CASE WHEN NOT EXISTS (
                SELECT 1 FROM records owner
                JOIN entity_types owner_type ON (owner_type.tenant_id, owner_type.project_id, owner_type.id)
                    = (owner.tenant_id, owner.project_id, owner.type_id)
                WHERE (owner.tenant_id, owner.project_id, owner.id)
                    = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{data,ownerId}'))
                    AND owner.deleted_at IS NULL
                    AND project_public_record_allows(owner.tenant_id, owner.project_id, owner.id, owner.created_by_member_id,
                        owner.attributes, owner_type.visibility, owner_type.read_group_ids, owner_type.visibility_rules)
            ) THEN event_payload #- '{data,ownerId}' ELSE event_payload END
            WHEN 'work_item.updated' THEN CASE
                WHEN event_payload #> '{data,titleChanged}' = 'true'::jsonb OR visible_fields.ids <> '[]'::jsonb
                    THEN jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids)
            END
            WHEN 'work_item.type_changed' THEN CASE WHEN prev_type_public.allowed THEN jsonb_set(
                jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids),
                '{data,droppedFieldIds}', visible_dropped_fields.ids)
            ELSE jsonb_set(
                jsonb_set(event_payload #- '{data,previousTypeId}' #- '{data,previousWorkflowId}' #- '{data,previousStatus}',
                    '{data,fieldIds}', visible_fields.ids),
                '{data,droppedFieldIds}', '[]'::jsonb)
            END
            ELSE event_payload
        END
        FROM records r
        JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
        LEFT JOIN LATERAL (
            SELECT EXISTS (
                SELECT 1 FROM entity_types prev_kind
                WHERE (prev_kind.tenant_id, prev_kind.project_id, prev_kind.id)
                    = (r.tenant_id, r.project_id, event_payload #>> '{data,previousTypeId}')
                  AND project_public_record_type_allows(prev_kind.visibility, prev_kind.read_group_ids)
                  AND prev_kind.visibility_rules = '[]'::jsonb
            ) AS allowed
        ) prev_type_public ON source_type = 'work_item.type_changed'
        LEFT JOIN LATERAL (
            SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
            FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,fieldIds}') = 'array'
                THEN event_payload #> '{data,fieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
            JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
                = (r.tenant_id, r.project_id, r.type_id, item.field_id #>> '{}')
            WHERE source_type IN ('work_item.updated', 'work_item.type_changed') AND jsonb_typeof(item.field_id) = 'string'
                AND project_public_field_allows(field.read_role_ids, field.read_group_ids)
        ) visible_fields ON source_type IN ('work_item.updated', 'work_item.type_changed')
        LEFT JOIN LATERAL (
            SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
            FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,droppedFieldIds}') = 'array'
                THEN event_payload #> '{data,droppedFieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
            JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
                = (r.tenant_id, r.project_id, event_payload #>> '{data,previousTypeId}', item.field_id #>> '{}')
            WHERE source_type = 'work_item.type_changed' AND prev_type_public.allowed
                AND jsonb_typeof(item.field_id) = 'string'
                AND project_public_field_allows(field.read_role_ids, field.read_group_ids)
        ) visible_dropped_fields ON source_type = 'work_item.type_changed'
        WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
            AND r.deleted_at IS NULL
            AND event_payload #>> '{resource,type}' = 'work_item'
            AND project_public_record_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id,
                r.attributes, kind.visibility, kind.read_group_ids, kind.visibility_rules)
    );
END;
$$;

CREATE FUNCTION project_record_audience_allows(scope_tenant text, scope_project text, record_id uuid, creator text, attributes jsonb, audience_rules jsonb, viewer text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT CASE WHEN audience_rules = '[]'::jsonb THEN true ELSE project_record_audience_path_allows(
        scope_tenant, scope_project, record_id, creator, attributes, audience_rules, viewer, ARRAY[record_id]) END
$$;

CREATE FUNCTION project_record_audience_path_allows(scope_tenant text, scope_project text, scope_record_id uuid, creator text, scope_attributes jsonb, audience_rules jsonb, viewer text, ancestry uuid[]) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT project_record_audience_path_allows_with_candidate(scope_tenant, scope_project, scope_record_id,
        creator, scope_attributes, audience_rules, viewer, ancestry, NULL, NULL, NULL)
$$;

CREATE FUNCTION project_record_audience_path_allows_with_candidate(scope_tenant text, scope_project text, scope_record_id uuid, creator text, scope_attributes jsonb, audience_rules jsonb, viewer text, ancestry uuid[], candidate_is_participant boolean, candidate_assignee_ids text[], candidate_role_assignments jsonb) RETURNS boolean
    LANGUAGE plpgsql STABLE
    AS $$
DECLARE
    audience_rule jsonb;
BEGIN
    FOR audience_rule IN
        SELECT rule FROM jsonb_array_elements(audience_rules) AS rules(rule)
        WHERE project_record_visibility_rule_matches(scope_attributes, rule)
    LOOP
        -- Every matching rule has at least one restriction and applications
        -- have no member identity. This also short-circuits customer events.
        IF NULLIF(viewer, '') IS NULL THEN
            RETURN false;
        END IF;

        IF audience_rule->'participants' = 'true'::jsonb AND NOT COALESCE(candidate_is_participant,
            project_record_is_participant(scope_tenant, scope_project, scope_record_id, creator, viewer)) THEN
            RETURN false;
        END IF;

        IF jsonb_array_length(COALESCE(audience_rule->'groupIds', '[]'::jsonb)) > 0 AND NOT EXISTS (
            SELECT 1 FROM tenant_permission_groups g
            JOIN tenant_permission_group_effective_members roster
                ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
            JOIN tenant_members member
                ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
            WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                AND permission_group_space_allows(g.tenant_id, g.space_id, scope_project, NULL, viewer)
                AND roster.member_id = viewer AND (audience_rule->'groupIds') ? g.id
        ) THEN
            RETURN false;
        END IF;

        IF audience_rule ? 'managersOf' THEN
            IF jsonb_typeof(audience_rule->'managersOf') IS DISTINCT FROM 'array' THEN
                RETURN false;
            END IF;
            IF jsonb_array_length(audience_rule->'managersOf') > 0 AND NOT project_record_manager_audience_allows(
                scope_tenant, scope_project, scope_record_id, creator, viewer, audience_rule->'managersOf',
                candidate_assignee_ids, candidate_role_assignments) THEN
                RETURN false;
            END IF;
        END IF;

        IF jsonb_array_length(COALESCE(audience_rule->'relatedParticipants', '[]'::jsonb)) > 0 THEN
            IF cardinality(ancestry) > 4 THEN
                RETURN false;
            END IF;

            IF NOT EXISTS (
                SELECT 1
                FROM jsonb_array_elements(audience_rule->'relatedParticipants') AS alternatives(selector)
                JOIN relation_defs definition
                    ON (definition.tenant_id, definition.project_id, definition.id) =
                       (scope_tenant, scope_project, selector->>'relationId')
                CROSS JOIN LATERAL (
                    SELECT link.target_id AS peer_id, definition.target_type_id AS peer_type_id, true AS forward
                    FROM record_links link
                    WHERE selector->>'direction' = 'forward'
                        AND (link.tenant_id, link.project_id, link.relation_id, link.source_id) =
                            (scope_tenant, scope_project, definition.id, scope_record_id)
                        AND (link.source_type_id, link.target_type_id) = (definition.source_type_id, definition.target_type_id)
                    UNION ALL
                    SELECT link.source_id, definition.source_type_id, false
                    FROM record_links link
                    WHERE selector->>'direction' = 'reverse'
                        AND (link.tenant_id, link.project_id, link.relation_id, link.target_id) =
                            (scope_tenant, scope_project, definition.id, scope_record_id)
                        AND (link.source_type_id, link.target_type_id) = (definition.source_type_id, definition.target_type_id)
                ) AS edge
                JOIN records peer
                    ON (peer.tenant_id, peer.project_id, peer.type_id, peer.id) =
                       (scope_tenant, scope_project, edge.peer_type_id, edge.peer_id)
                JOIN entity_types peer_type
                    ON (peer_type.tenant_id, peer_type.project_id, peer_type.id) =
                       (scope_tenant, scope_project, peer.type_id)
                WHERE peer.archived_at IS NULL AND peer.deleted_at IS NULL AND NOT (peer.id = ANY(ancestry))
                    AND (definition.target_field_id IS NULL OR (
                        (CASE WHEN edge.forward THEN peer.attributes ELSE scope_attributes END)->>definition.target_field_id
                        = definition.target_option_id
                    ))
                    AND (peer_type.visibility = 'project' OR project_record_is_participant(
                        scope_tenant, scope_project, peer.id, peer.created_by_member_id, viewer))
                    AND (cardinality(peer_type.read_group_ids) = 0 OR EXISTS (
                        SELECT 1 FROM tenant_permission_groups g
                        JOIN tenant_permission_group_effective_members roster
                            ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
                        JOIN tenant_members member
                            ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
                        WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                            AND permission_group_space_allows(g.tenant_id, g.space_id, scope_project, NULL, viewer)
                            AND roster.member_id = viewer AND g.id = ANY(peer_type.read_group_ids)
                    ))
                    AND CASE WHEN jsonb_array_length(COALESCE(selector->'roleIds', '[]'::jsonb)) = 0 THEN
                        project_record_is_participant(scope_tenant, scope_project, peer.id, peer.created_by_member_id, viewer)
                    ELSE EXISTS (
                        SELECT 1 FROM record_role_assignments assignment
                        WHERE (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.member_id) =
                              (scope_tenant, scope_project, peer.id, viewer)
                            AND (selector->'roleIds') ? assignment.role_id
                    ) END
                    AND CASE WHEN peer_type.visibility_rules = '[]'::jsonb THEN true ELSE
                        project_record_audience_path_allows(scope_tenant, scope_project, peer.id, peer.created_by_member_id,
                            peer.attributes, peer_type.visibility_rules, viewer, array_append(ancestry, peer.id))
                    END
            ) THEN
                RETURN false;
            END IF;
        END IF;
    END LOOP;

    RETURN true;
END;
$$;

CREATE FUNCTION project_record_is_participant(scope_tenant text, scope_project text, scope_record_id uuid, creator text, viewer text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT NULLIF(viewer, '') IS NOT NULL AND (
        COALESCE(creator = viewer, false)
        OR EXISTS (SELECT 1 FROM record_assignees a
            WHERE (a.tenant_id, a.project_id, a.record_id, a.member_id) = (scope_tenant, scope_project, scope_record_id, viewer))
        OR EXISTS (SELECT 1 FROM record_role_assignments a
            WHERE (a.tenant_id, a.project_id, a.record_id, a.member_id) = (scope_tenant, scope_project, scope_record_id, viewer))
    )
$$;

CREATE FUNCTION project_record_manager_audience_allows(scope_tenant text, scope_project text, scope_record_id uuid, creator text, viewer text, selectors jsonb, candidate_assignee_ids text[], candidate_role_assignments jsonb) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    WITH RECURSIVE source_limits AS (
        SELECT source.member_id, max(CASE WHEN selector->>'scope' = 'direct' THEN 1 ELSE 32 END) AS max_depth
        FROM jsonb_array_elements(selectors) AS alternatives(selector)
        CROSS JOIN LATERAL (
            SELECT creator AS member_id WHERE selector->>'source' = 'creator'
            UNION ALL
            SELECT assignment.member_id FROM record_assignees assignment
            WHERE selector->>'source' = 'assignee' AND candidate_assignee_ids IS NULL
                AND (assignment.tenant_id, assignment.project_id, assignment.record_id) =
                    (scope_tenant, scope_project, scope_record_id)
            UNION ALL
            SELECT unnest(candidate_assignee_ids) WHERE selector->>'source' = 'assignee'
            UNION ALL
            SELECT assignment.member_id FROM record_role_assignments assignment
            WHERE selector->>'source' = 'role' AND candidate_role_assignments IS NULL
                AND (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.role_id) =
                    (scope_tenant, scope_project, scope_record_id, selector->>'roleId')
            UNION ALL
            SELECT jsonb_array_elements_text(COALESCE(NULLIF(candidate_role_assignments->(selector->>'roleId'), 'null'::jsonb), '[]'::jsonb))
            WHERE selector->>'source' = 'role'
        ) AS source
        WHERE selector->>'scope' IN ('direct', 'chain')
        GROUP BY source.member_id
    ), manager_chain(member_id, depth, max_depth, visited) AS (
        SELECT member.id, 0, source.max_depth, ARRAY[member.id]
        FROM source_limits source
        JOIN tenant_members member ON (member.tenant_id, member.id) = (scope_tenant, source.member_id)
        WHERE member.disabled_at IS NULL AND NULLIF(viewer, '') IS NOT NULL
        UNION ALL
        SELECT manager.id, chain.depth + 1, chain.max_depth, array_append(chain.visited, manager.id)
        FROM manager_chain chain
        JOIN tenant_member_reporting_lines line ON (line.tenant_id, line.member_id) = (scope_tenant, chain.member_id)
        JOIN tenant_members manager ON (manager.tenant_id, manager.id) = (line.tenant_id, line.manager_id)
        WHERE chain.depth < chain.max_depth AND manager.disabled_at IS NULL
            AND NOT manager.id = ANY(chain.visited)
    )
    SELECT EXISTS (SELECT 1 FROM manager_chain WHERE member_id = viewer AND depth > 0)
$$;

CREATE FUNCTION project_record_visibility_condition(attributes jsonb, condition jsonb) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $$
    SELECT CASE condition->>'operator'
        WHEN 'is_empty' THEN empty
        WHEN 'is_not_empty' THEN NOT empty
        WHEN 'equals' THEN NOT empty AND COALESCE(value = condition->'value', false)
        WHEN 'not_equals' THEN NOT empty AND COALESCE(value <> condition->'value', false)
        ELSE false
    END
    FROM (SELECT attributes->(condition->>'fieldId') AS value) AS operand
    CROSS JOIN LATERAL (SELECT value IS NULL OR value IN ('null'::jsonb, '""'::jsonb) AS empty) AS operand_state
$$;

CREATE FUNCTION project_record_visibility_rule_matches(attributes jsonb, rule jsonb) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $$
    SELECT COALESCE(CASE rule->>'match'
        WHEN 'always' THEN true
        WHEN 'all' THEN bool_and(project_record_visibility_condition(attributes, condition))
        WHEN 'any' THEN bool_or(project_record_visibility_condition(attributes, condition))
    END, true)
    FROM jsonb_array_elements(rule->'conditions') AS conditions(condition)
$$;

CREATE FUNCTION project_scope_is_active(scope_tenant text, scope_project text) RETURNS boolean
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT EXISTS (SELECT 1 FROM active_projects project WHERE (project.tenant_id, project.id) = (scope_tenant, scope_project))
$$;

CREATE FUNCTION reject_record_collection_position_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'record collection position is immutable' USING ERRCODE = '23514';
END;
$$;

CREATE FUNCTION reject_record_number_series_identity_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'work item numbering series identity is immutable' USING ERRCODE = '23514';
END;
$$;

CREATE FUNCTION revoke_credentials_for_disabled_account() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE member_sessions SET revoked_at = GREATEST(statement_timestamp(), created_at)
    WHERE user_id = NEW.id AND revoked_at IS NULL;
    UPDATE member_access_tokens token SET revoked_at = GREATEST(statement_timestamp(), token.created_at)
    FROM tenant_members member
    WHERE member.user_id = NEW.id AND (token.tenant_id, token.member_id) = (member.tenant_id, member.id)
        AND token.revoked_at IS NULL;
    UPDATE account_sessions SET revoked_at = GREATEST(statement_timestamp(), authenticated_at)
    WHERE user_id = NEW.id AND revoked_at IS NULL;
    UPDATE account_setups SET revoked_at = GREATEST(statement_timestamp(), created_at)
    WHERE user_id = NEW.id AND consumed_at IS NULL AND revoked_at IS NULL;
    RETURN NEW;
END;
$$;

CREATE FUNCTION set_core_entity_updated_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.created_at);
    RETURN NEW;
END;
$$;

CREATE FUNCTION record_node_attempt_shared_facts(value jsonb) RETURNS jsonb
    LANGUAGE sql IMMUTABLE STRICT
    AS $$
    SELECT jsonb_build_array(value->'state', value->'closedAt', value->'invalidatedAt',
        value#>'{conclusion,optionId}', value#>'{conclusion,outcome}', value#>'{conclusion,source}', value#>'{conclusion,blocked}',
        COALESCE((
            SELECT jsonb_agg(vote->>'memberId' ORDER BY (vote->>'memberId') COLLATE "C")
            FROM jsonb_array_elements(COALESCE(NULLIF(value->'votes','null'::jsonb),'[]'::jsonb)) vote
            WHERE vote->>'revokedAt' IS NULL
        ),'[]'::jsonb));
$$;

CREATE FUNCTION advance_record_node_attempt_stamps() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    opinions jsonb;
BEGIN
    IF record_node_attempt_shared_facts(OLD.snapshot) IS DISTINCT FROM record_node_attempt_shared_facts(NEW.snapshot) THEN
        NEW.action_stamp := gen_random_uuid();
    END IF;

    WITH previous AS (
        SELECT vote->>'memberId' AS member_id, jsonb_build_array(vote->'conclusionId', vote->'comment') AS opinion
        FROM jsonb_array_elements(COALESCE(NULLIF(OLD.snapshot->'votes','null'::jsonb),'[]'::jsonb)) vote
        WHERE vote->>'revokedAt' IS NULL
    ), next_opinions AS (
        SELECT vote->>'memberId' AS member_id, jsonb_build_array(vote->'conclusionId', vote->'comment') AS opinion
        FROM jsonb_array_elements(COALESCE(NULLIF(NEW.snapshot->'votes','null'::jsonb),'[]'::jsonb)) vote
        WHERE vote->>'revokedAt' IS NULL
    )
    SELECT COALESCE(jsonb_object_agg(member_id, gen_random_uuid()),'{}'::jsonb) INTO opinions
    FROM previous FULL JOIN next_opinions USING (member_id)
    WHERE member_id IS NOT NULL AND previous.opinion IS DISTINCT FROM next_opinions.opinion;

    NEW.opinion_stamps := OLD.opinion_stamps || opinions;
    RETURN NEW;
END;
$$;

CREATE FUNCTION advance_record_node_roster_stamp() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    changed record;
BEGIN
    IF TG_OP = 'INSERT' THEN
        changed := NEW;
    ELSE
        changed := OLD;
    END IF;

    INSERT INTO record_node_roster_stamps
        (tenant_id, project_id, record_id, flow_config_revision, flow_key, node_id, member_id)
    SELECT r.tenant_id, r.project_id, r.id, changed.flow_config_revision, changed.flow_key, changed.node_id, changed.member_id
    FROM records r WHERE (r.tenant_id,r.project_id,r.id)=(changed.tenant_id,changed.project_id,changed.record_id)
    ON CONFLICT (tenant_id,project_id,record_id,flow_config_revision,flow_key,node_id,member_id) DO UPDATE
    SET stamp = EXCLUDED.stamp;
    RETURN NULL;
END;
$$;

CREATE FUNCTION advance_record_node_lifecycle_stamp() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.node_lifecycle_stamp := gen_random_uuid();
    RETURN NEW;
END;
$$;

CREATE FUNCTION touch_record_header_clock() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.record_header_generation := OLD.record_header_generation + 1;
    IF OLD.deleted_at IS DISTINCT FROM NEW.deleted_at THEN
        NEW.record_recycle_stamp := CASE WHEN NEW.deleted_at IS NOT NULL THEN gen_random_uuid() ELSE NULL END;
    END IF;
    NEW.record_header_changed_at := GREATEST(statement_timestamp(), OLD.record_header_changed_at, NEW.created_at);
    RETURN NEW;
END;
$$;

CREATE FUNCTION sync_record_field_clocks() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    previous_attributes jsonb := '{}'::jsonb;
    changed_at timestamptz := NEW.created_at;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.attributes IS NOT DISTINCT FROM NEW.attributes THEN
            RETURN NULL;
        END IF;
        previous_attributes := OLD.attributes;
        changed_at := GREATEST(statement_timestamp(), NEW.created_at);
    END IF;

    INSERT INTO record_field_clocks AS current_clock (tenant_id, project_id, record_id, field_id, generation, changed_at)
    SELECT NEW.tenant_id, NEW.project_id, NEW.id, COALESCE(current_field.key, previous_field.key), 1, changed_at
    FROM jsonb_each(NEW.attributes) AS current_field
    FULL JOIN jsonb_each(previous_attributes) AS previous_field USING (key)
    WHERE current_field.value IS DISTINCT FROM previous_field.value
    ON CONFLICT (tenant_id, project_id, record_id, field_id) DO UPDATE
    SET generation = current_clock.generation + 1,
        changed_at = GREATEST(current_clock.changed_at, excluded.changed_at);
    RETURN NULL;
END;
$$;

CREATE FUNCTION sync_record_assignment_clock() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    changed record;
    role_key text := '';
BEGIN
    IF TG_OP = 'INSERT' THEN
        changed := NEW;
    ELSE
        changed := OLD;
    END IF;
    IF TG_TABLE_NAME = 'record_role_assignments' THEN
        role_key := changed.role_id;
    END IF;

    INSERT INTO record_assignment_clocks AS current_clock (tenant_id, project_id, record_id, role_id, generation)
    SELECT r.tenant_id, r.project_id, r.id, role_key, 1 FROM records r
    WHERE (r.tenant_id, r.project_id, r.id)=(changed.tenant_id, changed.project_id, changed.record_id)
    ON CONFLICT (tenant_id, project_id, record_id, role_id) DO UPDATE
    SET generation = current_clock.generation + 1;
    RETURN NULL;
END;
$$;

CREATE FUNCTION set_project_template_draft_updated_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at);
    RETURN NEW;
END;
$$;

CREATE FUNCTION set_tenant_member_updated_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.joined_at := COALESCE(NEW.joined_at, NEW.created_at);
        NEW.updated_at := COALESCE(NEW.updated_at, GREATEST(NEW.created_at, NEW.disabled_at));
    ELSIF (NEW.name, NEW.employee_no, NEW.job_title, NEW.employment_type,
        NEW.work_email, NEW.work_phone, NEW.disabled_at, NEW.left_at)
        IS DISTINCT FROM (OLD.name, OLD.employee_no, OLD.job_title, OLD.employment_type,
        OLD.work_email, OLD.work_phone, OLD.disabled_at, OLD.left_at) THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, NEW.created_at, NEW.disabled_at, NEW.left_at);
        NEW.revision := OLD.revision + 1;
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION set_tenant_profile_updated_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, OLD.created_at);
    RETURN NEW;
END;
$$;

CREATE FUNCTION set_user_profile_updated_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF (NEW.id, NEW.created_at, NEW.creation_source, NEW.created_by_user_id, NEW.created_by_tenant_id, NEW.created_by_member_id)
        IS DISTINCT FROM (OLD.id, OLD.created_at, OLD.creation_source, OLD.created_by_user_id, OLD.created_by_tenant_id, OLD.created_by_member_id) THEN
        RAISE EXCEPTION 'account creation provenance is immutable' USING ERRCODE = '23514';
    END IF;

    IF OLD.status = 'closed' AND (NEW.status, NEW.closed_at) IS DISTINCT FROM (OLD.status, OLD.closed_at) THEN
        RAISE EXCEPTION 'a closed account cannot be reopened' USING ERRCODE = '23514';
    END IF;

    IF (NEW.name, NEW.nickname, NEW.given_name, NEW.family_name, NEW.avatar_url, NEW.locale, NEW.time_zone,
            NEW.status, NEW.suspended_at, NEW.closed_at)
        IS DISTINCT FROM (OLD.name, OLD.nickname, OLD.given_name, OLD.family_name, OLD.avatar_url,
            OLD.locale, OLD.time_zone, OLD.status, OLD.suspended_at, OLD.closed_at) THEN
        NEW.updated_at := GREATEST(statement_timestamp(), OLD.updated_at, OLD.created_at, NEW.suspended_at, NEW.closed_at);
        NEW.revision := OLD.revision + 1;
    ELSE
        NEW.updated_at := OLD.updated_at;
        NEW.revision := OLD.revision;
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION audit_user_account_lifecycle() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.creation_source = 'tenant_admin' AND NOT EXISTS (
            SELECT 1 FROM tenant_members member
            WHERE (member.tenant_id, member.id) = (NEW.created_by_tenant_id, NEW.created_by_member_id)
                AND member.user_id IS NOT DISTINCT FROM NEW.created_by_user_id
        ) THEN
            RAISE EXCEPTION 'account creator must match a tenant member' USING ERRCODE = '23514';
        END IF;
        INSERT INTO user_account_audit_events (user_id, revision, action, new_status, occurred_at, actor_user_id, actor_tenant_id, actor_member_id)
        VALUES (NEW.id, NEW.revision, 'created', NEW.status, NEW.created_at, NEW.created_by_user_id, NEW.created_by_tenant_id, NEW.created_by_member_id);
    ELSIF NEW.status IS DISTINCT FROM OLD.status THEN
        INSERT INTO user_account_audit_events (user_id, revision, action, previous_status, new_status, occurred_at)
        VALUES (NEW.id, NEW.revision, CASE NEW.status WHEN 'active' THEN 'reactivated' ELSE NEW.status END,
            OLD.status, NEW.status, NEW.updated_at);
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION subscription_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb, consumer_installation text) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT CASE WHEN source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked') THEN (
        SELECT project_customer_event(scope_tenant, scope_project, source_type, event_payload)
        FROM event_outbox o
        JOIN cross_space_event_authorizations captured_grant ON (captured_grant.event_id, captured_grant.installation_id) =
            (o.event_id, consumer_installation)
        JOIN application_installations installation ON (installation.tenant_id, installation.id) =
            (o.tenant_id, captured_grant.installation_id)
        JOIN application_project_grants source_grant ON (source_grant.tenant_id, source_grant.installation_id, source_grant.project_id, source_grant.authorization_id) =
            (o.tenant_id, installation.id, event_payload #>> '{data,sourceProjectId}', captured_grant.source_authorization_id)
        JOIN application_project_grants target_grant ON (target_grant.tenant_id, target_grant.installation_id, target_grant.project_id, target_grant.authorization_id) =
            (o.tenant_id, installation.id, event_payload #>> '{data,targetProjectId}', captured_grant.target_authorization_id)
        WHERE (o.tenant_id, o.project_id, o.event_type, o.event_id) =
            (scope_tenant, scope_project, source_type, event_payload->>'event_id')
          AND o.customer_visible AND o.cross_space_authorizations_captured
          AND o.customer_payload->'event_id' = event_payload->'event_id'
          AND o.customer_payload->'resource' = event_payload->'resource'
          AND o.customer_payload->'data' = event_payload->'data'
          AND installation.revoked_at IS NULL AND 'events:read' = ANY(installation.authorized_scopes)
    ) ELSE project_customer_event(scope_tenant, scope_project, source_type, event_payload) END
    WHERE customer_event_project_scopes_active(scope_tenant, scope_project, source_type, event_payload)
$$;

CREATE FUNCTION space_audit_actor_is_local(details jsonb) RETURNS boolean
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog'
    AS $$
    SELECT details->'initiatedHere' IS DISTINCT FROM 'false'::jsonb
$$;

CREATE FUNCTION rotate_plan_edge_mutation_stamp() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF (to_jsonb(NEW) - ARRAY['mutation_stamp','predecessor_task_id','target_task_id','source_task_id'])
        IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['mutation_stamp','predecessor_task_id','target_task_id','source_task_id']) THEN
        NEW.mutation_stamp := gen_random_uuid();
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION rotate_node_intent_grant_stamp() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    NEW.node_intent_grant_stamp := gen_random_uuid();
    RETURN NEW;
END
$$;

CREATE FUNCTION enforce_immutable_account_owner() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.managed_by_tenant_id IS DISTINCT FROM OLD.managed_by_tenant_id THEN
        RAISE EXCEPTION 'account ownership is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION enforce_member_account_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.user_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM users
        WHERE id = NEW.user_id AND (managed_by_tenant_id IS NULL OR managed_by_tenant_id = NEW.tenant_id)
    ) THEN
        RAISE EXCEPTION 'member account scope mismatch' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION enforce_account_setup_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM users WHERE id = NEW.user_id AND managed_by_tenant_id IS NOT DISTINCT FROM NEW.tenant_id
    ) THEN
        RAISE EXCEPTION 'setup account scope mismatch' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION require_personal_account() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND managed_by_tenant_id IS NULL) THEN
        RAISE EXCEPTION 'personal account required' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

REVOKE EXECUTE ON FUNCTION automation_active_node_dwell_opened_at(jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION automation_collection_occurrence(jsonb, timestamp with time zone, timestamp with time zone, date, boolean) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION automation_extract_iso_date_attributes(jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION automation_extract_node_plan_dates(jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION capture_cross_space_event_authorizations(text, text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION check_cross_space_link_project_endpoints() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cross_space_candidate_field_condition_result(jsonb, text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cross_space_candidate_path_mediators(text, text, text, uuid, text, text, text, jsonb, boolean) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cross_space_candidate_scope_allows(jsonb, text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cross_space_candidate_scope_allows(jsonb, text, text, text, text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cross_space_candidate_scope_allows(jsonb, text, text, text, text, text, text, jsonb, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION customer_event_project_scopes_active(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION enqueue_cross_project_node_start_jobs(text, text, uuid, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION parse_work_item_uuid(text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION permission_group_space_allows(text, text, text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION preserve_panorama_view_scope() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION preserve_project_view_scope() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_configuration_audit_allows(text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_public_record_type_allows(text, text[]) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_public_record_allows(text, text, uuid, text, jsonb, text, text[], jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_public_field_allows(text[], text[]) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_cross_space_customer_event(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_event(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_non_link_event(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_record_recycle_event(text, text, text, jsonb, boolean) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_review_element_event(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_review_issue_event(text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_record_import_event(text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_single_project_event(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_customer_work_item_event(text, text, text, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_audience_allows(text, text, uuid, text, jsonb, jsonb, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_audience_path_allows(text, text, uuid, text, jsonb, jsonb, text, uuid[]) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_audience_path_allows_with_candidate(text, text, uuid, text, jsonb, jsonb, text, uuid[], boolean, text[], jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_is_participant(text, text, uuid, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_manager_audience_allows(text, text, uuid, text, text, jsonb, text[], jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_visibility_condition(jsonb, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_record_visibility_rule_matches(jsonb, jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION project_scope_is_active(text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION reject_record_collection_position_change() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION reject_record_number_series_identity_change() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION revoke_credentials_for_disabled_account() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION set_core_entity_updated_at() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION record_node_attempt_shared_facts(jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION advance_record_node_attempt_stamps() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION advance_record_node_roster_stamp() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION advance_record_node_lifecycle_stamp() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION touch_record_header_clock() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION sync_record_field_clocks() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION sync_record_assignment_clock() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION set_project_template_draft_updated_at() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION set_tenant_member_updated_at() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION set_tenant_profile_updated_at() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION set_user_profile_updated_at() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION audit_user_account_lifecycle() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION subscription_customer_event(text, text, text, jsonb, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION space_audit_actor_is_local(jsonb) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION rotate_plan_edge_mutation_stamp() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION rotate_node_intent_grant_stamp() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION enforce_immutable_account_owner() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION enforce_member_account_scope() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION enforce_account_setup_scope() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION require_personal_account() FROM PUBLIC;

CREATE TABLE tenants (
    id text NOT NULL,
    name text NOT NULL,
    slug text NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    created_by_user_id uuid,
    CONSTRAINT tenants_slug_check CHECK ((slug COLLATE "C") ~ '^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$'
        AND slug NOT IN ('account', 'api', 'www', 'admin', 'static', 'assets', 'cdn', 'mail', 'smtp',
            'app', 'login', 'sso', 'auth', 'status', 'help', 'docs', 'support', 'platform', 'system', 'root')),
    CONSTRAINT tenants_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT tenants_pkey PRIMARY KEY (id),
    CONSTRAINT tenants_slug_key UNIQUE (slug)
);

CREATE TABLE users (
    id uuid NOT NULL,
    managed_by_tenant_id text,
    name text NOT NULL,
    nickname text,
    created_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    updated_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    creation_source text DEFAULT 'database' NOT NULL,
    created_by_user_id uuid,
    created_by_tenant_id text,
    created_by_member_id text,
    last_login_at timestamp with time zone,
    avatar_url text,
    locale text,
    time_zone text,
    given_name text,
    family_name text,
    status text DEFAULT 'active'::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    suspended_at timestamp with time zone,
    closed_at timestamp with time zone,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    node_intent_grant_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    CONSTRAINT users_avatar_url_check CHECK (((octet_length(avatar_url) >= 1) AND (octet_length(avatar_url) <= 2048))),
    CONSTRAINT users_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT users_nickname_check CHECK (nickname = btrim(nickname) AND char_length(nickname) BETWEEN 1 AND 120),
    CONSTRAINT users_family_name_check CHECK (((char_length(family_name) >= 1) AND (char_length(family_name) <= 120) AND (family_name = btrim(family_name)))),
    CONSTRAINT users_given_name_check CHECK (((char_length(given_name) >= 1) AND (char_length(given_name) <= 120) AND (given_name = btrim(given_name)))),
    CONSTRAINT users_id_uuid_version CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT users_locale_check CHECK (((octet_length(locale) >= 1) AND (octet_length(locale) <= 35))),
    CONSTRAINT users_revision_check CHECK ((revision > 0)),
    CONSTRAINT users_status_timestamps CHECK (
        (status = 'active' AND suspended_at IS NULL AND closed_at IS NULL)
        OR (status = 'suspended' AND suspended_at IS NOT NULL AND suspended_at >= created_at AND closed_at IS NULL)
        OR (status = 'closed' AND suspended_at IS NULL AND closed_at IS NOT NULL AND closed_at >= created_at)),
    CONSTRAINT users_time_zone_check CHECK (((octet_length(time_zone) >= 1) AND (octet_length(time_zone) <= 128))),
    CONSTRAINT users_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT users_pkey PRIMARY KEY (id),
    CONSTRAINT users_created_by_user_fkey FOREIGN KEY (created_by_user_id) REFERENCES users(id),
    CONSTRAINT users_id_managed_by_tenant_key UNIQUE (id, managed_by_tenant_id),
    CONSTRAINT users_managed_by_tenant_fkey FOREIGN KEY (managed_by_tenant_id) REFERENCES tenants(id),
    CONSTRAINT users_creation_provenance CHECK (
        (creation_source = 'tenant_admin' AND created_by_tenant_id IS NOT NULL AND created_by_member_id IS NOT NULL)
        OR (creation_source = 'sso' AND created_by_user_id IS NULL AND created_by_tenant_id IS NOT NULL AND created_by_member_id IS NULL)
        OR (creation_source IN ('operator', 'database', 'self_registration') AND created_by_user_id IS NULL AND created_by_tenant_id IS NULL AND created_by_member_id IS NULL))
);

CREATE TABLE tenant_members (
    tenant_id text NOT NULL,
    id text NOT NULL,
    kind text DEFAULT 'human'::text NOT NULL,
    user_id uuid,
    disabled_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    name text,
    employee_no text,
    job_title text,
    employment_type text,
    work_email text,
    work_phone text,
    revision bigint DEFAULT 1 NOT NULL,
    joined_at timestamp with time zone NOT NULL,
    left_at timestamp with time zone,
    last_login_at timestamp with time zone,
    status text GENERATED ALWAYS AS (
CASE
    WHEN (left_at IS NOT NULL) THEN 'left'::text
    WHEN (disabled_at IS NOT NULL) THEN 'suspended'::text
    ELSE 'active'::text
END) STORED,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    node_intent_grant_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    CONSTRAINT tenant_members_account_matches_kind CHECK (((kind = 'human'::text) = (user_id IS NOT NULL))),
    CONSTRAINT tenant_members_agent_name CHECK (((kind = 'human'::text) OR (name IS NOT NULL))),
    CONSTRAINT tenant_members_kind_check CHECK ((kind = ANY (ARRAY['human'::text, 'agent'::text]))),
    CONSTRAINT tenant_members_departure_order CHECK (((left_at IS NULL) OR ((disabled_at IS NOT NULL) AND (left_at >= disabled_at) AND (left_at >= joined_at)))),
    CONSTRAINT tenant_members_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT tenant_members_profile_text CHECK (((employee_no = btrim(employee_no)) AND ((char_length(employee_no) >= 1) AND (char_length(employee_no) <= 80)) AND (job_title = btrim(job_title)) AND ((char_length(job_title) >= 1) AND (char_length(job_title) <= 120)) AND (employment_type = btrim(employment_type)) AND ((char_length(employment_type) >= 1) AND (char_length(employment_type) <= 80)) AND (work_email = btrim(work_email)) AND ((char_length(work_email) >= 1) AND (char_length(work_email) <= 254)) AND (work_phone = btrim(work_phone)) AND ((char_length(work_phone) >= 1) AND (char_length(work_phone) <= 40)))),
    CONSTRAINT tenant_members_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_members_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT tenant_members_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT tenant_members_tenant_id_user_id_key UNIQUE (tenant_id, user_id),
    CONSTRAINT tenant_members_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id),
    CONSTRAINT tenant_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id),
    CONSTRAINT tenant_members_account_key UNIQUE (tenant_id, id, user_id)
);

CREATE TABLE spaces (
    tenant_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    icon_key text DEFAULT ''::text NOT NULL,
    base_time_zone text DEFAULT 'UTC'::text NOT NULL,
    show_late_nodes boolean DEFAULT false NOT NULL,
    settings_revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    lifecycle_revision bigint DEFAULT 1 NOT NULL,
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    creation_idempotency_member_id text,
    creation_idempotency_key text,
    creation_request_hash bytea,
    CONSTRAINT spaces_base_time_zone_check CHECK (((char_length(base_time_zone) >= 1) AND (char_length(base_time_zone) <= 128))),
    CONSTRAINT spaces_icon_key_check CHECK ((icon_key = ANY (ARRAY[''::text, 'building'::text, 'code'::text, 'film'::text, 'layers'::text, 'rocket'::text, 'shapes'::text]))),
    CONSTRAINT spaces_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT spaces_lifecycle_revision_check CHECK ((lifecycle_revision > 0)),
    CONSTRAINT spaces_settings_revision_check CHECK ((settings_revision > 0)),
    CONSTRAINT spaces_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT spaces_tombstone_complete CHECK ((((deleted_at IS NULL) AND (deleted_by_member_id IS NULL)) OR ((deleted_at IS NOT NULL) AND (deleted_by_member_id IS NOT NULL) AND (lifecycle_revision > 1)))),
    CONSTRAINT spaces_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT spaces_deleted_by_member_fkey FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT spaces_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id),
    CONSTRAINT spaces_creation_idempotency_check CHECK (
        (creation_idempotency_member_id IS NULL AND creation_idempotency_key IS NULL AND creation_request_hash IS NULL)
        OR (creation_idempotency_member_id IS NOT NULL
            AND creation_idempotency_key IS NOT NULL
            AND creation_request_hash IS NOT NULL
            AND (creation_idempotency_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text
            AND octet_length(creation_request_hash) = 32)
    )
);

CREATE TABLE space_audit_events (
    id text NOT NULL,
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    details jsonb NOT NULL,
    occurred_at timestamp with time zone NOT NULL,
    resource_type text,
    resource_id text,
    resource_revision bigint,
    resource_name text
    CONSTRAINT space_audit_events_resource_name_check CHECK (resource_name <> ''),
    CONSTRAINT space_audit_events_details_check CHECK ((jsonb_typeof(details) = 'object'::text)),
    CONSTRAINT space_audit_resource_shape CHECK ((((resource_type IS NULL) AND (resource_id IS NULL) AND (resource_revision IS NULL)) OR ((resource_type IS NOT NULL) AND (resource_id IS NOT NULL) AND ((resource_type COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND ((resource_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND ((resource_revision IS NULL) OR (resource_revision > 0))))),
    CONSTRAINT space_audit_events_pkey PRIMARY KEY (id),
    CONSTRAINT space_audit_events_tenant_id_space_id_id_key UNIQUE (tenant_id, space_id, id),
    CONSTRAINT space_audit_events_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT space_audit_events_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id)
);

CREATE TABLE space_event_outbox (
    "position" bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME space_event_outbox_position_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    event_id text NOT NULL,
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    event_type text NOT NULL,
    schema_version integer NOT NULL,
    payload jsonb NOT NULL,
    occurred_at timestamp with time zone NOT NULL,
    CONSTRAINT space_event_outbox_payload_check CHECK ((jsonb_typeof(payload) = 'object'::text)),
    CONSTRAINT space_event_outbox_schema_version_check CHECK ((schema_version > 0)),
    CONSTRAINT space_event_outbox_event_id_key UNIQUE (event_id),
    CONSTRAINT space_event_outbox_pkey PRIMARY KEY ("position"),
    CONSTRAINT space_event_outbox_tenant_id_space_id_event_id_fkey FOREIGN KEY (tenant_id, space_id, event_id) REFERENCES space_audit_events(tenant_id, space_id, id)
);

CREATE TABLE projects (
    tenant_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    current_config_revision bigint,
    space_id text NOT NULL,
    template_id text,
    template_revision bigint,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    search_metadata_changed_at timestamptz,
    lifecycle_revision bigint DEFAULT 1 NOT NULL,
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    access_requests_enabled boolean NOT NULL DEFAULT false,
    CONSTRAINT project_template_revision_pair CHECK (((template_id IS NULL) = (template_revision IS NULL))),
    CONSTRAINT projects_current_config_revision_check CHECK ((current_config_revision > 0)),
    CONSTRAINT projects_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT projects_lifecycle_revision_check CHECK ((lifecycle_revision > 0)),
    CONSTRAINT projects_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT projects_tombstone_complete CHECK ((((deleted_at IS NULL) AND (deleted_by_member_id IS NULL)) OR ((deleted_at IS NOT NULL) AND (deleted_by_member_id IS NOT NULL) AND (lifecycle_revision > 1)))),
    CONSTRAINT projects_business_line_space_unique UNIQUE (tenant_id, id, space_id),
    CONSTRAINT projects_creation_template_identity UNIQUE (tenant_id, id, template_id),
    CONSTRAINT projects_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT projects_tenant_space_id_unique UNIQUE (tenant_id, space_id, id),
    CONSTRAINT projects_deleted_by_member_fkey FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT projects_space_fk FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT projects_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE applications (
    id text NOT NULL,
    tenant_id text NOT NULL,
    name text NOT NULL,
    visibility text NOT NULL,
    scopes text[] NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT applications_name_check CHECK (((char_length(btrim(name)) >= 1) AND (char_length(btrim(name)) <= 120))),
    CONSTRAINT applications_scopes_check CHECK (((cardinality(scopes) >= 1) AND (cardinality(scopes) <= 5) AND (array_position(scopes, NULL::text) IS NULL) AND (scopes <@ ARRAY['projects:read'::text, 'work_items:read'::text, 'work_items:write'::text, 'events:read'::text, 'events:manage'::text]))),
    CONSTRAINT applications_visibility_check CHECK ((visibility = ANY (ARRAY['private'::text, 'shared'::text]))),
    CONSTRAINT applications_pkey PRIMARY KEY (id),
    CONSTRAINT applications_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE application_installations (
    tenant_id text NOT NULL,
    id text NOT NULL,
    application_id text NOT NULL,
    authorized_scopes text[] NOT NULL,
    credential_revision bigint DEFAULT 1 NOT NULL,
    secret_digest bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    CONSTRAINT application_installations_authorized_scopes_check CHECK (((cardinality(authorized_scopes) >= 1) AND (cardinality(authorized_scopes) <= 5) AND (array_position(authorized_scopes, NULL::text) IS NULL) AND (authorized_scopes <@ ARRAY['projects:read'::text, 'work_items:read'::text, 'work_items:write'::text, 'events:read'::text, 'events:manage'::text]))),
    CONSTRAINT application_installations_credential_revision_check CHECK ((credential_revision > 0)),
    CONSTRAINT application_installations_secret_digest_check CHECK ((octet_length(secret_digest) = 32)),
    CONSTRAINT application_installations_id_key UNIQUE (id),
    CONSTRAINT application_installations_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT application_installations_tenant_id_id_application_id_key UNIQUE (tenant_id, id, application_id),
    CONSTRAINT application_installations_application_id_fkey FOREIGN KEY (application_id) REFERENCES applications(id),
    CONSTRAINT application_installations_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE application_access_tokens (
    digest bytea NOT NULL,
    tenant_id text NOT NULL,
    installation_id text NOT NULL,
    credential_revision bigint NOT NULL,
    scopes text[] NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT application_access_tokens_credential_revision_check CHECK ((credential_revision > 0)),
    CONSTRAINT application_access_tokens_digest_check CHECK ((octet_length(digest) = 32)),
    CONSTRAINT application_access_tokens_scopes_check CHECK (((cardinality(scopes) >= 1) AND (cardinality(scopes) <= 5) AND (array_position(scopes, NULL::text) IS NULL) AND (scopes <@ ARRAY['projects:read'::text, 'work_items:read'::text, 'work_items:write'::text, 'events:read'::text, 'events:manage'::text]))),
    CONSTRAINT application_access_tokens_pkey PRIMARY KEY (digest),
    CONSTRAINT application_access_tokens_tenant_id_installation_id_fkey FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations(tenant_id, id)
);

CREATE TABLE application_management_audit (
    "position" bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME application_management_audit_position_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    tenant_id text NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    application_id text NOT NULL,
    installation_id text,
    project_id text,
    details jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT application_management_audit_details_check CHECK ((jsonb_typeof(details) = 'object'::text)),
    CONSTRAINT application_management_audit_pkey PRIMARY KEY ("position"),
    CONSTRAINT application_management_audit_application_id_fkey FOREIGN KEY (application_id) REFERENCES applications(id),
    CONSTRAINT application_management_audit_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT application_management_audit_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id),
    CONSTRAINT application_management_audit_tenant_id_installation_id_app_fkey FOREIGN KEY (tenant_id, installation_id, application_id) REFERENCES application_installations(tenant_id, id, application_id),
    CONSTRAINT application_management_audit_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE application_project_grants (
    tenant_id text NOT NULL,
    installation_id text NOT NULL,
    project_id text NOT NULL,
    role text NOT NULL,
    authorization_id bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME application_project_grants_authorization_id_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    automation_assign boolean NOT NULL DEFAULT false,
    assignment_generation bigint NOT NULL DEFAULT 0,
    CONSTRAINT application_project_grants_role_check CHECK ((role = ANY (ARRAY['editor'::text, 'viewer'::text]))),
    CONSTRAINT application_project_grants_authorization_id_key UNIQUE (authorization_id),
    CONSTRAINT application_project_grants_pkey PRIMARY KEY (tenant_id, installation_id, project_id),
    CONSTRAINT application_project_grants_tenant_id_installation_id_fkey FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations(tenant_id, id),
    CONSTRAINT application_project_grants_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    CONSTRAINT application_project_grants_assignment_check CHECK (
        assignment_generation >= 0 AND (NOT automation_assign OR (role = 'editor' AND assignment_generation > 0))
    )
);

CREATE TABLE automation_rules (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    current_revision bigint NOT NULL,
    deleted_at timestamptz,
    deleted_by_member_id text,
    CONSTRAINT automation_rules_current_revision_check CHECK ((current_revision > 0)),
    CONSTRAINT automation_rules_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT automation_rules_tombstone_check CHECK ((deleted_at IS NULL) = (deleted_by_member_id IS NULL)),
    CONSTRAINT automation_rules_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT automation_rules_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    CONSTRAINT automation_rules_deleter_fkey FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE automation_rule_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    revision bigint NOT NULL,
    name text NOT NULL,
    installation_id text NOT NULL,
    authorization_id bigint NOT NULL,
    enabled boolean NOT NULL,
    trigger jsonb NOT NULL,
    trigger_event_type text GENERATED ALWAYS AS ((trigger ->> 'eventType'::text)) STORED NOT NULL,
    conditions jsonb NOT NULL,
    condition_match text DEFAULT 'all' NOT NULL,
    actions jsonb NOT NULL,
    start_position bigint NOT NULL,
    created_by_member_id text NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    recurrence_generation bigint,
    recurrence_started_at timestamp with time zone,
    recurrence_active_since timestamp with time zone,
    collection_generation bigint,
    collection_active_since timestamp with time zone,
    schedule_generation bigint,
    schedule_active_since timestamp with time zone,
    schedule_generation_key bigint GENERATED ALWAYS AS (COALESCE(schedule_generation, 0)) STORED NOT NULL,
    assignment_generation bigint NOT NULL DEFAULT 0,
    CONSTRAINT automation_rule_revisions_condition_match_check CHECK (condition_match IN ('all', 'any')),
    CONSTRAINT automation_rule_revisions_actions_check CHECK (
        jsonb_typeof(actions) = 'array' AND jsonb_array_length(actions) BETWEEN 1 AND 10
        AND NOT jsonb_path_exists(actions, '$[*] ? (@.type() != "object")')),
    CONSTRAINT automation_rule_revisions_authorization_id_check CHECK ((authorization_id > 0)),
    CONSTRAINT automation_rule_revisions_collection_check CHECK ((((trigger_event_type <> 'automation.collection_scheduled'::text) AND ((trigger -> 'collection'::text) IS NULL) AND (collection_generation IS NULL) AND (collection_active_since IS NULL)) OR ((trigger_event_type = 'automation.collection_scheduled'::text) AND ((jsonb_typeof((trigger -> 'collection'::text)) = 'object'::text) IS TRUE) AND (collection_generation IS NOT NULL) AND ((collection_generation >= 1) AND (collection_generation <= revision)) AND (((collection_active_since IS NULL) AND (NOT enabled)) OR ((collection_active_since IS NOT NULL) AND isfinite(collection_active_since)))))),
    CONSTRAINT automation_rule_revisions_conditions_check CHECK ((jsonb_typeof(conditions) = 'array'::text)),
    CONSTRAINT automation_rule_revisions_name_check CHECK (((char_length(btrim(name)) >= 1) AND (char_length(btrim(name)) <= 120))),
    CONSTRAINT automation_rule_revisions_recurrence_check CHECK ((((recurrence_started_at IS NULL) = (recurrence_active_since IS NULL)) AND (((recurrence_generation IS NULL) AND (recurrence_started_at IS NULL) AND ((trigger #> '{deadline,recurrence}'::text[]) IS NULL)) OR ((recurrence_generation IS NOT NULL) AND ((recurrence_generation >= 1) AND (recurrence_generation <= revision)) AND (trigger_event_type = 'work_item.date_reached'::text) AND ((jsonb_typeof((trigger #> '{deadline,recurrence}'::text[])) = 'object'::text) IS TRUE) AND (((recurrence_started_at IS NULL) AND (NOT enabled)) OR ((recurrence_started_at IS NOT NULL) AND isfinite(recurrence_started_at) AND isfinite(recurrence_active_since) AND (recurrence_active_since >= recurrence_started_at))))))),
    CONSTRAINT automation_rule_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT automation_rule_revisions_schedule_check CHECK (
        (trigger_event_type = 'automation.recurring_scheduled'
            AND jsonb_typeof(trigger->'schedule') IS NOT DISTINCT FROM 'object'
            AND NOT (trigger ?| ARRAY['typeId','fieldId','statusId','nodeId','nodeIds','workflowId','deadline','dwell','collection'])
            AND conditions = '[]'::jsonb AND condition_match = 'all'
            AND jsonb_array_length(actions) = 1 AND actions->0->>'kind' IS NOT DISTINCT FROM 'send_metric_digest'
            AND schedule_generation IS NOT NULL AND schedule_generation BETWEEN 1 AND revision
            AND (schedule_active_since IS NOT NULL OR NOT enabled)
            AND (schedule_active_since IS NULL OR isfinite(schedule_active_since)))
        OR (trigger_event_type <> 'automation.recurring_scheduled' AND NOT (trigger ? 'schedule')
            AND NOT (actions @> '[{"kind":"send_metric_digest"}]'::jsonb)
            AND schedule_generation IS NULL AND schedule_active_since IS NULL)),
    CONSTRAINT automation_rule_revisions_start_position_check CHECK ((start_position >= 0)),
    CONSTRAINT automation_rule_revisions_trigger_check CHECK ((jsonb_typeof(trigger) = 'object'::text)),
    CONSTRAINT automation_rule_revisions_trigger_event_type_check CHECK ((trigger_event_type = ANY (ARRAY['work_item.created'::text, 'work_item.updated'::text, 'work_item.status_changed'::text, 'work_item.node_completed'::text, 'work_item.node_activated'::text, 'work_item.assignees_changed'::text, 'work_item.date_reached'::text, 'work_item.dwell_elapsed'::text, 'automation.collection_scheduled'::text, 'automation.recurring_scheduled'::text]))),
    CONSTRAINT automation_rule_revisions_collection_revision_key UNIQUE (tenant_id, project_id, rule_id, revision, collection_generation),
    CONSTRAINT automation_rule_revisions_schedule_revision_key UNIQUE (tenant_id, project_id, rule_id, revision, schedule_generation_key),
    CONSTRAINT automation_rule_revisions_pkey PRIMARY KEY (tenant_id, project_id, rule_id, revision),
    CONSTRAINT automation_rule_revisions_collection_generation_fk FOREIGN KEY (tenant_id, project_id, rule_id, collection_generation) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision),
    CONSTRAINT automation_rule_revisions_recurrence_generation_fk FOREIGN KEY (tenant_id, project_id, rule_id, recurrence_generation) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision),
    CONSTRAINT automation_rule_revisions_schedule_generation_fk FOREIGN KEY (tenant_id, project_id, rule_id, schedule_generation) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision),
    CONSTRAINT automation_rule_revisions_tenant_id_created_by_member_id_fkey FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT automation_rule_revisions_tenant_id_installation_id_fkey FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations(tenant_id, id),
    CONSTRAINT automation_rule_revisions_tenant_id_project_id_rule_id_fkey FOREIGN KEY (tenant_id, project_id, rule_id) REFERENCES automation_rules(tenant_id, project_id, id),
    CONSTRAINT automation_rule_revisions_assignment_check CHECK (
        assignment_generation >= 0
        AND (assignment_generation > 0) = (actions @> '[{"kind":"set_assignees"}]'::jsonb)
    )
);

CREATE TABLE automation_collection_batches (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    rule_id text NOT NULL,
    generation bigint NOT NULL,
    rule_revision bigint NOT NULL,
    occurrence_date date NOT NULL,
    scheduled_for timestamp with time zone NOT NULL,
    enrollment_cutoff bigint NOT NULL,
    cursor_position bigint DEFAULT 0 NOT NULL,
    matched_count integer DEFAULT 0 NOT NULL,
    succeeded_count integer DEFAULT 0 NOT NULL,
    failed_count integer DEFAULT 0 NOT NULL,
    skipped_count integer DEFAULT 0 NOT NULL,
    status text DEFAULT 'running'::text NOT NULL,
    started_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    finished_at timestamp with time zone,
    CONSTRAINT automation_collection_batches_check CHECK (((cursor_position >= 0) AND (cursor_position <= enrollment_cutoff))),
    CONSTRAINT automation_collection_batches_check1 CHECK (((status = 'running'::text) = (finished_at IS NULL))),
    CONSTRAINT automation_collection_batches_check2 CHECK ((matched_count = ((succeeded_count + failed_count) + skipped_count))),
    CONSTRAINT automation_collection_batches_check3 CHECK ((isfinite(occurrence_date) AND isfinite(scheduled_for))),
    CONSTRAINT automation_collection_batches_enrollment_cutoff_check CHECK ((enrollment_cutoff >= 0)),
    CONSTRAINT automation_collection_batches_failed_count_check CHECK ((failed_count >= 0)),
    CONSTRAINT automation_collection_batches_matched_count_check CHECK ((matched_count >= 0)),
    CONSTRAINT automation_collection_batches_skipped_count_check CHECK ((skipped_count >= 0)),
    CONSTRAINT automation_collection_batches_status_check CHECK ((status = ANY (ARRAY['running'::text, 'completed'::text, 'canceled'::text]))),
    CONSTRAINT automation_collection_batches_succeeded_count_check CHECK ((succeeded_count >= 0)),
    CONSTRAINT automation_collection_batches_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT automation_collection_batches_tenant_id_project_id_rule_id__key UNIQUE (tenant_id, project_id, rule_id, generation, occurrence_date),
    CONSTRAINT automation_collection_batches_tenant_id_project_id_rule_id_key1 UNIQUE (tenant_id, project_id, rule_id, rule_revision, id),
    CONSTRAINT automation_collection_batche_tenant_id_project_id_rule_id_fkey1 FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision, generation) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision, collection_generation),
    CONSTRAINT automation_collection_batches_tenant_id_project_id_rule_id_fkey FOREIGN KEY (tenant_id, project_id, rule_id, generation) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision)
);

CREATE TABLE entity_types (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    key text NOT NULL,
    name text NOT NULL,
    is_task boolean DEFAULT false NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    workflow jsonb,
    visibility text DEFAULT 'project'::text NOT NULL,
    action_policy jsonb,
    read_group_ids text[] DEFAULT '{}'::text[] NOT NULL,
    visibility_rules jsonb DEFAULT '[]'::jsonb NOT NULL,
    disabled boolean DEFAULT false NOT NULL,
    work_time_tracking text DEFAULT ''::text NOT NULL,
    overall_schedule jsonb,
    CONSTRAINT entity_type_visibility_rules_shape CHECK ((jsonb_typeof(visibility_rules) = 'array'::text)),
    CONSTRAINT entity_types_action_policy_check CHECK (((action_policy IS NULL) OR (jsonb_typeof(action_policy) = 'object'::text))),
    CONSTRAINT entity_types_overall_schedule_check CHECK (
CASE
    WHEN (overall_schedule IS NULL) THEN true
    WHEN ((NOT is_task) AND (jsonb_typeof(overall_schedule) = 'object'::text) AND (jsonb_typeof((overall_schedule -> 'roleIds'::text)) = 'array'::text)) THEN ((overall_schedule ?& ARRAY['dateRangeFieldId'::text, 'estimateFieldId'::text, 'roleIds'::text]) AND ((overall_schedule - ARRAY['dateRangeFieldId'::text, 'estimateFieldId'::text, 'roleIds'::text]) = '{}'::jsonb) AND (jsonb_typeof((overall_schedule -> 'dateRangeFieldId'::text)) = 'string'::text) AND (((overall_schedule ->> 'dateRangeFieldId'::text) COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (jsonb_typeof((overall_schedule -> 'estimateFieldId'::text)) = 'string'::text) AND (((overall_schedule ->> 'estimateFieldId'::text) COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND ((overall_schedule ->> 'dateRangeFieldId'::text) <> (overall_schedule ->> 'estimateFieldId'::text)) AND ((jsonb_array_length((overall_schedule -> 'roleIds'::text)) >= 1) AND (jsonb_array_length((overall_schedule -> 'roleIds'::text)) <= 80)) AND (jsonb_path_query_array((overall_schedule -> 'roleIds'::text), 'strict $[*]?(@.type() == "string" && @ like_regex "^[A-Za-z0-9_.-]{1,128}$")'::jsonpath) = (overall_schedule -> 'roleIds'::text)))
    ELSE false
END),
    CONSTRAINT entity_types_read_group_ids_check CHECK (((cardinality(read_group_ids) <= 80) AND (array_position(read_group_ids, NULL::text) IS NULL))),
    CONSTRAINT entity_types_visibility_check CHECK ((visibility = ANY (ARRAY['project'::text, 'participants'::text]))),
    CONSTRAINT entity_types_work_time_tracking_check CHECK ((work_time_tracking = ANY (ARRAY[''::text, 'disabled'::text, 'work_item'::text, 'node'::text, 'all'::text]))),
    CONSTRAINT entity_types_workflow_check CHECK (((workflow IS NULL) OR (jsonb_typeof(workflow) = 'object'::text))),
    CONSTRAINT entity_types_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT entity_types_tenant_id_project_id_key_key UNIQUE (tenant_id, project_id, key),
    CONSTRAINT entity_types_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE project_config_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL,
    snapshot jsonb NOT NULL,
    published_at timestamp with time zone DEFAULT now() NOT NULL,
    definition jsonb NOT NULL,
    related_view_bindings jsonb DEFAULT '{}'::jsonb NOT NULL CHECK (jsonb_typeof(related_view_bindings) = 'object'),
    definition_draft_revision bigint,
    preview_confirmation_digest text,
    restored_from_revision bigint,
    CONSTRAINT project_config_definition_check CHECK ((jsonb_typeof(definition) = 'object'::text)),
    CONSTRAINT project_config_definition_draft_revision_check CHECK ((definition_draft_revision > 0)),
    CONSTRAINT project_config_preview_digest_valid CHECK (((preview_confirmation_digest IS NULL) OR (preview_confirmation_digest ~ '^[0-9a-f]{64}$'::text))),
    CONSTRAINT project_config_restore_order CHECK ((restored_from_revision < revision)),
    CONSTRAINT project_config_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_config_revisions_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT project_config_revisions_pkey PRIMARY KEY (tenant_id, project_id, revision),
    CONSTRAINT project_config_revisions_definition_draft_key UNIQUE (tenant_id, project_id, definition_draft_revision),
    CONSTRAINT project_config_revisions_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    CONSTRAINT project_config_restore_source_fk FOREIGN KEY (tenant_id, project_id, restored_from_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision)
);

CREATE TABLE project_record_flows (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    config_revision bigint NOT NULL,
    type_id text NOT NULL,
    flow_key text NOT NULL,
    snapshot jsonb NOT NULL,
    status_colors jsonb
    CONSTRAINT project_record_flows_status_colors_check CHECK (jsonb_typeof(status_colors) = 'object'),
    CONSTRAINT project_record_flows_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT project_record_flows_pkey PRIMARY KEY (tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT project_record_flows_tenant_id_project_id_config_revision_fkey FOREIGN KEY (tenant_id, project_id, config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision)
);

CREATE TABLE project_record_number_series (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    prefix text NOT NULL,
    next_number bigint DEFAULT 1 NOT NULL,
    CONSTRAINT project_record_number_series_id_check CHECK (((id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT project_record_number_series_next_number_check CHECK ((next_number > 0)),
    CONSTRAINT project_record_number_series_prefix_check CHECK (((prefix COLLATE "C") ~ '^[A-Z][A-Z0-9]{0,11}$'::text)),
    CONSTRAINT project_record_number_series_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT project_record_number_series_prefix_unique UNIQUE (tenant_id, project_id, prefix),
    CONSTRAINT project_record_number_series_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE space_business_line_directories (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    CONSTRAINT space_business_line_directories_revision_check CHECK ((revision > 0)),
    CONSTRAINT space_business_line_directories_pkey PRIMARY KEY (tenant_id, space_id),
    CONSTRAINT space_business_line_directories_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id)
);

CREATE TABLE space_business_lines (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id text NOT NULL,
    parent_id text,
    name text NOT NULL,
    sort_position integer NOT NULL,
    active boolean NOT NULL,
    routing_key text,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    CONSTRAINT space_business_lines_check CHECK ((parent_id <> id)),
    CONSTRAINT space_business_lines_name_check CHECK (((length(btrim(name)) >= 1) AND (length(btrim(name)) <= 120))),
    CONSTRAINT space_business_lines_routing_key_check CHECK ((routing_key ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT space_business_lines_sort_position_check CHECK (((sort_position >= 0) AND (sort_position <= 1000000))),
    CONSTRAINT space_business_lines_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT space_business_lines_pkey PRIMARY KEY (tenant_id, space_id, id),
    CONSTRAINT space_business_lines_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES space_business_line_directories(tenant_id, space_id),
    CONSTRAINT space_business_lines_tenant_id_space_id_parent_id_fkey FOREIGN KEY (tenant_id, space_id, parent_id) REFERENCES space_business_lines(tenant_id, space_id, id) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE records (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    type_id text NOT NULL,
    title text NOT NULL,
    status text DEFAULT 'todo'::text NOT NULL,
    attributes jsonb DEFAULT '{}'::jsonb NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    config_revision bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    archived_at timestamp with time zone,
    planned_start_date date,
    planned_due_date date,
    estimate_minutes integer,
    flow_key text NOT NULL,
    created_by_member_id text,
    flow_revision_override bigint,
    flow_config_revision bigint GENERATED ALWAYS AS (COALESCE(flow_revision_override, config_revision)) STORED NOT NULL,
    business_line_id text,
    business_line_space_id text,
    inactive_role_ids jsonb,
    number_series_id text,
    record_number bigint,
    node_lifecycle_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    status_entered_at timestamp with time zone,
    status_entered_revision bigint,
    collection_position bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME records_collection_position_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    recovered_revision bigint DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now(),
    record_header_generation bigint DEFAULT 1 NOT NULL CHECK (record_header_generation > 0),
    record_recycle_stamp uuid,
    record_header_changed_at timestamp with time zone,
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    node_intent_grant_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    manual_rank text COLLATE "C"
    CONSTRAINT records_manual_rank_check CHECK (manual_rank ~ '^[-0-9a-z]{0,127}[0-9a-z]$'),
    terminated_at timestamp with time zone,
    terminated_by_member_id text,
    termination_reason_id text,
    termination_note text,
    frozen_at timestamp with time zone,
    frozen_by_member_id text,
    freeze_note text,
    CONSTRAINT records_recycle_stamp_matches_deletion CHECK ((deleted_at IS NULL) = (record_recycle_stamp IS NULL)),
    CONSTRAINT record_deleted_actor_requires_time CHECK (((deleted_at IS NOT NULL) OR (deleted_by_member_id IS NULL))),
    CONSTRAINT records_attributes_check CHECK ((jsonb_typeof(attributes) = 'object'::text)),
    CONSTRAINT records_business_line_columns_match CHECK (((business_line_id IS NULL) = (business_line_space_id IS NULL))),
    CONSTRAINT records_collection_position_check CHECK ((collection_position > 0)),
    CONSTRAINT records_id_uuid_version CHECK ((NOT (uuid_extract_version(id) IS DISTINCT FROM (7)::smallint))),
    CONSTRAINT records_inactive_role_ids_check CHECK (((inactive_role_ids IS NULL) OR ((jsonb_typeof(inactive_role_ids) = 'array'::text) AND (jsonb_array_length(inactive_role_ids) <= 80) AND (NOT jsonb_path_exists(inactive_role_ids, '$[*]?(@.type() != "string")'::jsonpath))))),
    CONSTRAINT records_number_series_pair CHECK ((((number_series_id IS NULL) = (record_number IS NULL)) AND ((record_number IS NULL) OR (record_number > 0)))),
    CONSTRAINT records_recovered_revision_valid CHECK (((recovered_revision >= 0) AND (recovered_revision <= revision))),
    CONSTRAINT records_revision_check CHECK ((revision > 0)),
    CONSTRAINT records_schedule_valid CHECK ((((planned_start_date IS NULL) OR ((planned_start_date >= '0001-01-01'::date) AND (planned_start_date <= '9999-12-31'::date))) AND ((planned_due_date IS NULL) OR ((planned_due_date >= '0001-01-01'::date) AND (planned_due_date <= '9999-12-31'::date))) AND ((estimate_minutes IS NULL) OR ((estimate_minutes >= 0) AND (estimate_minutes <= 525600))) AND ((planned_start_date IS NULL) OR (planned_due_date IS NULL) OR (planned_start_date <= planned_due_date)))),
    CONSTRAINT records_status_check CHECK ((status ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT records_status_entered_pair_check CHECK ((((status_entered_at IS NULL) = (status_entered_revision IS NULL)) AND ((status_entered_revision IS NULL) OR ((status_entered_revision >= 1) AND (status_entered_revision <= revision))))),
    CONSTRAINT records_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT records_title_check CHECK (((length(btrim(title)) >= 1) AND (length(btrim(title)) <= 200))),
    CONSTRAINT records_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT records_tenant_id_project_id_type_id_id_key UNIQUE (tenant_id, project_id, type_id, id),
    CONSTRAINT record_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CONSTRAINT records_business_line_fk FOREIGN KEY (tenant_id, business_line_space_id, business_line_id) REFERENCES space_business_lines(tenant_id, space_id, id),
    CONSTRAINT records_business_line_project_space_fk FOREIGN KEY (tenant_id, project_id, business_line_space_id) REFERENCES projects(tenant_id, id, space_id),
    CONSTRAINT records_number_series_fk FOREIGN KEY (tenant_id, project_id, number_series_id) REFERENCES project_record_number_series(tenant_id, project_id, id),
    CONSTRAINT records_pinned_flow_fk FOREIGN KEY (tenant_id, project_id, flow_config_revision, type_id, flow_key) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT records_tenant_id_created_by_member_id_fkey FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT records_tenant_id_project_id_config_revision_fkey FOREIGN KEY (tenant_id, project_id, config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT records_tenant_id_project_id_type_id_fkey FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types(tenant_id, project_id, id),
    CONSTRAINT records_termination_requires_time CHECK (
        terminated_at IS NOT NULL OR (terminated_by_member_id IS NULL AND termination_reason_id IS NULL AND termination_note IS NULL)
    ),
    CONSTRAINT records_termination_reason_id_check CHECK (
        termination_reason_id IS NULL OR (termination_reason_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
    ),
    CONSTRAINT records_termination_note_length CHECK (
        termination_note IS NULL OR length(termination_note) <= 1000
    ),
    CONSTRAINT records_freeze_requires_time CHECK (
        frozen_at IS NOT NULL OR (frozen_by_member_id IS NULL AND freeze_note IS NULL)
    ),
    CONSTRAINT records_freeze_note_length CHECK (
        freeze_note IS NULL OR length(freeze_note) <= 1000
    )
);

CREATE TABLE automation_runs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    trigger_event_id text,
    trigger_position bigint NOT NULL,
    status text NOT NULL,
    reason_code text,
    source_record_id uuid,
    result_record_id uuid,
    processed_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    scheduled_for timestamp with time zone,
    source_node_id text,
    source_node_attempt integer,
    source_status_id text,
    source_entered_at timestamp with time zone,
    occurrence_date date,
    date_phase text,
    collection_batch_id uuid,
    schedule_generation bigint,
    schedule_generation_key bigint GENERATED ALWAYS AS (COALESCE(schedule_generation, 0)) STORED NOT NULL,
    origin_kind text GENERATED ALWAYS AS (CASE WHEN schedule_generation IS NULL THEN 'work_item' ELSE 'metric_digest' END) STORED NOT NULL,
    steps jsonb,
    CONSTRAINT automation_runs_collection_origin_check CHECK (((collection_batch_id IS NULL) OR ((scheduled_for IS NOT NULL) AND (source_node_id IS NULL) AND (source_entered_at IS NULL)))),
    CONSTRAINT automation_runs_date_occurrence_check CHECK (schedule_generation IS NOT NULL OR
        (((occurrence_date IS NULL) AND (date_phase IS NULL)) OR ((occurrence_date IS NOT NULL) AND (date_phase IS NOT NULL) AND
            (date_phase = ANY (ARRAY['early'::text, 'due'::text, 'late'::text])) AND (scheduled_for IS NOT NULL) AND (source_entered_at IS NULL)))),
    CONSTRAINT automation_runs_digest_origin_check CHECK (
        (schedule_generation IS NULL AND source_record_id IS NOT NULL)
        OR (schedule_generation IS NOT NULL AND schedule_generation BETWEEN 1 AND rule_revision
            AND source_record_id IS NULL AND result_record_id IS NULL AND trigger_event_id IS NULL
            AND scheduled_for IS NOT NULL AND isfinite(scheduled_for) AND occurrence_date IS NOT NULL AND isfinite(occurrence_date)
            AND num_nonnulls(source_node_id,source_node_attempt,source_status_id,source_entered_at,date_phase,collection_batch_id) = 0)),
    CONSTRAINT automation_runs_origin_scope_key UNIQUE (tenant_id, project_id, id, origin_kind),
    CONSTRAINT automation_runs_dwell_source_check CHECK ((((source_entered_at IS NULL) AND (source_status_id IS NULL)) OR ((source_entered_at IS NOT NULL) AND isfinite(source_entered_at) AND (scheduled_for IS NOT NULL) AND (scheduled_for > source_entered_at) AND (((source_status_id IS NOT NULL) AND ((source_status_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (source_node_id IS NULL)) OR ((source_status_id IS NULL) AND (source_node_id IS NOT NULL)))))),
    CONSTRAINT automation_runs_reason_code_check CHECK ((reason_code ~ '^[a-z][a-z0-9_]{0,79}$'::text)),
    CONSTRAINT automation_runs_source_node_check CHECK ((((source_node_id IS NULL) AND (source_node_attempt IS NULL)) OR ((scheduled_for IS NOT NULL) AND (source_node_id IS NOT NULL) AND ((source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (source_node_attempt IS NOT NULL) AND (source_node_attempt > 0)))),
    CONSTRAINT automation_runs_status_check CHECK ((status = ANY (ARRAY['succeeded'::text, 'skipped'::text, 'failed'::text]))),
    CONSTRAINT automation_runs_trigger_origin_check CHECK (((trigger_event_id IS NULL) <> (scheduled_for IS NULL))),
    CONSTRAINT automation_runs_trigger_position_check CHECK ((trigger_position > 0)),
    CONSTRAINT automation_runs_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT automation_runs_tenant_id_project_id_rule_id_rule_revision__key UNIQUE (tenant_id, project_id, rule_id, rule_revision, trigger_event_id),
    CONSTRAINT automation_runs_collection_batch_scope_fk FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision, collection_batch_id) REFERENCES automation_collection_batches(tenant_id, project_id, rule_id, rule_revision, id),
    CONSTRAINT automation_runs_tenant_id_project_id_result_record_id_fkey FOREIGN KEY (tenant_id, project_id, result_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT automation_runs_rule_revision_scope_fk FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision, schedule_generation_key)
        REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision, schedule_generation_key),
    CONSTRAINT automation_runs_tenant_id_project_id_source_record_id_fkey FOREIGN KEY (tenant_id, project_id, source_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT automation_runs_source_scope_key UNIQUE (tenant_id, project_id, id, source_record_id),
    CONSTRAINT automation_runs_steps_check
		CHECK (steps IS NULL OR (
			jsonb_typeof(steps) = 'array'
			AND jsonb_array_length(steps) BETWEEN 1 AND 10
		))
);

CREATE TABLE project_templates (
    tenant_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_by_member_id text NOT NULL,
    snapshot jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    space_id text NOT NULL,
    current_revision bigint,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    lifecycle_revision bigint DEFAULT 1 NOT NULL,
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    CONSTRAINT project_template_definition_check CHECK (jsonb_typeof(snapshot -> 'definition') IS NOT DISTINCT FROM 'object'),
    CONSTRAINT project_template_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT project_template_tombstone_complete CHECK (((deleted_at IS NULL) = (deleted_by_member_id IS NULL))),
    CONSTRAINT project_templates_current_revision_check CHECK ((current_revision > 0)),
    CONSTRAINT project_templates_description_check CHECK ((length(description) <= 500)),
    CONSTRAINT project_templates_lifecycle_revision_check CHECK ((lifecycle_revision > 0)),
    CONSTRAINT project_templates_name_check CHECK (((length(btrim(name)) >= 1) AND (length(btrim(name)) <= 120))),
    CONSTRAINT project_templates_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT project_templates_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT project_templates_scoped_identity UNIQUE (tenant_id, id, space_id),
    CONSTRAINT project_template_deleted_by_member_fkey FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT project_template_owned_space_fk FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT project_templates_tenant_id_created_by_member_id_fkey FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT project_templates_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE work_item_type_reuses (
    tenant_id text NOT NULL,
    target_project_id text NOT NULL,
    id uuid NOT NULL CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7),
    source_project_id text,
    source_template_id text,
    source_space_id text NOT NULL,
    source_type_id text NOT NULL,
    target_type_id text,
    created_by_member_id text NOT NULL,
    source_approved_by_member_id text,
    group_mappings jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(group_mappings) = 'object'),
    state text NOT NULL CHECK (state IN ('pending','active','blocked','detached')),
    source_revision bigint NOT NULL DEFAULT 0 CHECK (source_revision >= 0),
    target_project_revision bigint NOT NULL DEFAULT 0 CHECK (target_project_revision >= 0),
    last_issue_code text,
    consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    next_attempt_at timestamp with time zone DEFAULT clock_timestamp(),
    created_at timestamp with time zone NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamp with time zone NOT NULL DEFAULT clock_timestamp(),
    detached_at timestamp with time zone,
    PRIMARY KEY (tenant_id, target_project_id, id),
    CHECK ((source_project_id IS NULL) <> (source_template_id IS NULL)),
    CHECK (source_project_id IS DISTINCT FROM target_project_id),
    CHECK ((state = 'detached') = (detached_at IS NOT NULL)),
    CHECK (next_attempt_at IS NOT NULL OR state IN ('blocked','detached')),
    CHECK ((target_type_id IS NULL) = (source_revision = 0) AND (source_revision = 0) = (target_project_revision = 0)),
    FOREIGN KEY (tenant_id, target_project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, source_project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, source_template_id) REFERENCES project_templates(tenant_id, id),
    FOREIGN KEY (tenant_id, source_space_id) REFERENCES spaces(tenant_id, id),
    FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, source_approved_by_member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE audit_events (
    id text NOT NULL,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    actor_member_id text,
    request_id text NOT NULL,
    event_type text NOT NULL,
    resource_type text NOT NULL,
    resource_id text NOT NULL,
    resource_revision bigint,
    details jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL,
    private_changes jsonb,
    actor_application_id text,
    actor_installation_id text,
    actor_automation_run_id text,
    actor_cross_space_sync_job_id text,
    actor_work_item_type_reuse_id uuid,
    caused_by_automation_run_id text,
    caused_by_automation_project_id text,
    cross_space_sync_record_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (actor_cross_space_sync_job_id IS NOT NULL) THEN (resource_id)::uuid
    ELSE NULL::uuid
END) STORED,
    CONSTRAINT audit_events_actor_identity CHECK (
        (actor_work_item_type_reuse_id IS NULL AND ((((actor_cross_space_sync_job_id IS NULL) AND (((actor_member_id IS NOT NULL) AND (actor_application_id IS NULL) AND (actor_installation_id IS NULL)) OR ((actor_member_id IS NULL) AND (actor_application_id IS NOT NULL) AND (actor_installation_id IS NOT NULL)) OR ((event_type = 'work_item.node_activated'::text) AND (request_id = 'cross-project-node-start'::text) AND (actor_member_id IS NULL) AND (actor_application_id IS NULL) AND (actor_installation_id IS NULL)) OR ((request_id = 'plan-deliverable-auto-complete'::text) AND (resource_type = 'work_item'::text) AND (event_type = ANY (ARRAY['work_item.node_completed'::text, 'work_item.node_activated'::text, 'work_item.status_changed'::text])) AND ((event_type <> 'work_item.node_completed'::text) OR (COALESCE((details ->> 'completionTrigger'::text), ''::text) = 'deliverables'::text)) AND (actor_member_id IS NULL) AND (actor_application_id IS NULL) AND (actor_installation_id IS NULL) AND (actor_automation_run_id IS NULL)))) OR ((actor_cross_space_sync_job_id IS NOT NULL) AND (actor_member_id IS NULL) AND (actor_application_id IS NULL) AND (actor_installation_id IS NULL) AND (actor_automation_run_id IS NULL) AND (((resource_type = 'work_item'::text) AND (event_type = ANY (ARRAY['work_item.updated'::text, 'work_item.status_changed'::text, 'work_item.node_completed'::text, 'work_item.node_activated'::text, 'work_item.node_assignees_changed'::text, 'work_item.roles_changed'::text, 'work_item.node_confirmations_revoked'::text])) AND ((event_type <> 'work_item.node_assignees_changed'::text) OR ((COALESCE((details ->> 'nodeId'::text), ''::text) COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text))) OR ((resource_type = 'work_item'::text) AND (event_type = 'work_item.archived'::text) AND (request_id = actor_cross_space_sync_job_id) AND (resource_revision IS NOT NULL) AND (resource_revision > 0) AND (COALESCE(jsonb_typeof((details -> 'archivedAt'::text)), ''::text) = 'string'::text) AND (details = jsonb_build_object('archivedAt', (details -> 'archivedAt'::text)))) OR ((resource_type = 'work_item_plan'::text) AND (event_type = 'work_item.plan_updated'::text))))))) OR
        (actor_work_item_type_reuse_id IS NOT NULL AND actor_member_id IS NULL AND actor_application_id IS NULL
            AND actor_installation_id IS NULL AND actor_automation_run_id IS NULL AND actor_cross_space_sync_job_id IS NULL
            AND request_id IS NOT DISTINCT FROM 'work-item-type-reuse:' || actor_work_item_type_reuse_id::text
            AND ((event_type = 'project.config_published' AND resource_type = 'project_config' AND resource_id = project_id)
                OR (event_type = 'project.cross_space_field_bindings_updated' AND resource_type = 'project_cross_space_field_bindings' AND resource_id = project_id)
                OR (event_type IN ('project.type_reuse_synced','project.type_reuse_blocked') AND resource_type = 'work_item_type_reuse'
                    AND resource_id = actor_work_item_type_reuse_id::text)))
    ),
    CONSTRAINT audit_events_automation_causation_pair CHECK (((caused_by_automation_project_id IS NULL) = (caused_by_automation_run_id IS NULL))),
    CONSTRAINT audit_events_automation_causation_scope CHECK (((caused_by_automation_run_id IS NULL) OR ((resource_type = 'work_item'::text) AND ((event_type = ANY (ARRAY['work_item.node_completed'::text, 'work_item.node_activated'::text, 'work_item.status_changed'::text])) OR ((event_type = 'work_item.archived'::text) AND (actor_cross_space_sync_job_id IS NOT NULL))) AND (actor_member_id IS NULL) AND (actor_application_id IS NULL) AND (actor_installation_id IS NULL) AND (actor_automation_run_id IS NULL) AND ((actor_cross_space_sync_job_id IS NOT NULL) OR (request_id = 'plan-deliverable-auto-complete'::text) OR ((request_id = 'cross-project-node-start'::text) AND (event_type = 'work_item.node_activated'::text)))))),
    CONSTRAINT audit_events_check CHECK (((actor_automation_run_id IS NULL) OR (actor_application_id IS NOT NULL))),
    CONSTRAINT audit_events_cross_space_sync_record_canonical CHECK (((actor_cross_space_sync_job_id IS NULL) OR (resource_id = (cross_space_sync_record_id)::text))),
    CONSTRAINT audit_events_private_changes_check CHECK (((private_changes IS NULL) OR (jsonb_typeof(private_changes) = 'array'::text))),
    CONSTRAINT audit_events_resource_revision_check CHECK ((resource_revision > 0)),
    CONSTRAINT audit_events_pkey PRIMARY KEY (id),
    CONSTRAINT audit_events_tenant_id_project_id_id_key UNIQUE (tenant_id, project_id, id),
    CONSTRAINT audit_events_application_actor_fk FOREIGN KEY (tenant_id, actor_installation_id, actor_application_id) REFERENCES application_installations(tenant_id, id, application_id),
    CONSTRAINT audit_events_automation_causation_run_fk FOREIGN KEY (tenant_id, caused_by_automation_project_id, caused_by_automation_run_id) REFERENCES automation_runs(tenant_id, project_id, id),
    CONSTRAINT audit_events_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT audit_events_tenant_id_project_id_actor_automation_run_id_fkey FOREIGN KEY (tenant_id, project_id, actor_automation_run_id) REFERENCES automation_runs(tenant_id, project_id, id),
    CONSTRAINT audit_events_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    CONSTRAINT audit_events_work_item_type_reuse_actor_fk
    FOREIGN KEY (tenant_id, project_id, actor_work_item_type_reuse_id)
    REFERENCES work_item_type_reuses(tenant_id, target_project_id, id)
);

CREATE TABLE automation_deadline_occurrences (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    record_id uuid NOT NULL,
    source_date date NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    node_attempt integer DEFAULT 0 NOT NULL,
    CONSTRAINT automation_deadline_occurrence_node_check CHECK ((((node_id = ''::text) AND (node_attempt = 0)) OR (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (node_attempt > 0)))),
    CONSTRAINT automation_deadline_occurrences_pkey PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision, record_id, source_date, node_id, node_attempt),
    CONSTRAINT automation_deadline_occurrenc_tenant_id_project_id_record__fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT automation_deadline_occurrenc_tenant_id_project_id_rule_id_fkey FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision)
);

CREATE TABLE automation_deadline_series (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    generation bigint NOT NULL,
    record_id uuid NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    node_attempt integer DEFAULT 0 NOT NULL,
    source_date date NOT NULL,
    next_local_date date,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT automation_deadline_series_check CHECK ((((node_id = ''::text) AND (node_attempt = 0)) OR (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (node_attempt > 0)))),
    CONSTRAINT automation_deadline_series_pkey PRIMARY KEY (tenant_id, project_id, rule_id, generation, record_id, node_id, node_attempt, source_date),
    CONSTRAINT automation_deadline_series_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT automation_deadline_series_tenant_id_project_id_rule_id_ge_fkey FOREIGN KEY (tenant_id, project_id, rule_id, generation) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision)
);

CREATE TABLE automation_dwell_occurrences (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    record_id uuid NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    entry_revision bigint NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT automation_dwell_occurrences_check CHECK (((node_id = ''::text) OR (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (entry_revision <= 2147483647)))),
    CONSTRAINT automation_dwell_occurrences_entry_revision_check CHECK ((entry_revision > 0)),
    CONSTRAINT automation_dwell_occurrences_pkey PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision, record_id, node_id, entry_revision),
    CONSTRAINT automation_dwell_occurrences_tenant_id_project_id_record_i_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT automation_dwell_occurrences_tenant_id_project_id_rule_id__fkey FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision)
);

CREATE TABLE automation_record_date_values (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    record_id uuid NOT NULL,
    field_id text NOT NULL,
    value_date date NOT NULL,
    CONSTRAINT automation_record_date_values_field_id_check CHECK (((field_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT automation_record_date_values_pkey PRIMARY KEY (tenant_id, project_id, record_id, field_id),
    CONSTRAINT automation_record_date_values_tenant_id_project_id_type_id_fkey FOREIGN KEY (tenant_id, project_id, type_id, record_id) REFERENCES records(tenant_id, project_id, type_id, id) ON UPDATE CASCADE ON DELETE CASCADE
);

CREATE TABLE record_plan_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    revision bigint NOT NULL,
    record_revision bigint NOT NULL,
    flow_config_revision bigint,
    flow_key text,
    node_schedules jsonb NOT NULL,
    milestones jsonb NOT NULL,
    date_rules jsonb,
    CONSTRAINT record_plan_revisions_check CHECK (((flow_config_revision IS NULL) = (flow_key IS NULL))),
    CONSTRAINT record_plan_revisions_date_rules_check CHECK (((date_rules IS NULL) OR ((jsonb_typeof(date_rules) = 'array'::text) AND (jsonb_array_length(date_rules) <= 250)))),
    CONSTRAINT record_plan_revisions_milestones_check CHECK ((jsonb_typeof(milestones) = 'array'::text)),
    CONSTRAINT record_plan_revisions_node_schedules_check CHECK ((jsonb_typeof(node_schedules) = 'array'::text)),
    CONSTRAINT record_plan_revisions_record_revision_check CHECK ((record_revision > 0)),
    CONSTRAINT record_plan_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT record_plan_revisions_pkey PRIMARY KEY (tenant_id, project_id, record_id, revision),
    CONSTRAINT record_plan_revisions_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE automation_record_node_dates (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    plan_revision bigint NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    node_id text NOT NULL,
    start_date date,
    due_date date,
    CONSTRAINT automation_record_node_dates_check CHECK (((start_date IS NOT NULL) OR (due_date IS NOT NULL))),
    CONSTRAINT automation_record_node_dates_check1 CHECK (((start_date IS NULL) OR (due_date IS NULL) OR (start_date <= due_date))),
    CONSTRAINT automation_record_node_dates_flow_config_revision_check CHECK ((flow_config_revision > 0)),
    CONSTRAINT automation_record_node_dates_flow_key_check CHECK (((flow_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT automation_record_node_dates_node_id_check CHECK (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT automation_record_node_dates_pkey PRIMARY KEY (tenant_id, project_id, record_id, node_id),
    CONSTRAINT automation_record_node_dates_tenant_id_project_id_record__fkey1 FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT automation_record_node_dates_tenant_id_project_id_record_i_fkey FOREIGN KEY (tenant_id, project_id, record_id, plan_revision) REFERENCES record_plan_revisions(tenant_id, project_id, record_id, revision) ON DELETE CASCADE
);

CREATE TABLE automation_rule_progress (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    last_position bigint NOT NULL,
    CONSTRAINT automation_rule_progress_last_position_check CHECK ((last_position >= 0)),
    CONSTRAINT automation_rule_progress_pkey PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision),
    CONSTRAINT automation_rule_progress_tenant_id_project_id_rule_id_rule_fkey FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision)
);

CREATE TABLE automation_template_activations (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    preset_id text NOT NULL,
    project_config_revision bigint NOT NULL,
    rule_id text NOT NULL,
    activated_rule_revision bigint NOT NULL,
    CONSTRAINT automation_template_activations_activated_rule_revision_check CHECK ((activated_rule_revision = 1)),
    CONSTRAINT automation_template_activations_preset_id_check CHECK ((preset_id ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT automation_template_activation_tenant_id_project_id_rule_id_key UNIQUE (tenant_id, project_id, rule_id),
    CONSTRAINT automation_template_activations_pkey PRIMARY KEY (tenant_id, project_id, preset_id),
    CONSTRAINT automation_template_activatio_tenant_id_project_id_project_fkey FOREIGN KEY (tenant_id, project_id, project_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT automation_template_activatio_tenant_id_project_id_rule_id_fkey FOREIGN KEY (tenant_id, project_id, rule_id, activated_rule_revision) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision)
);

CREATE TABLE cross_project_node_start_jobs (
    id bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME cross_project_node_start_jobs_id_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    ready_at timestamp with time zone DEFAULT now() NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    CONSTRAINT cross_project_node_start_jobs_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT cross_project_node_start_jobs_pkey PRIMARY KEY (id),
    CONSTRAINT cross_project_node_start_jobs_tenant_id_project_id_record__fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE tasks (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    owner_id uuid,
    base_duration_workdays integer,
    node_binding_stamp uuid DEFAULT gen_random_uuid() NOT NULL,
    CONSTRAINT tasks_base_duration_workdays_check CHECK (((base_duration_workdays >= 1) AND (base_duration_workdays <= 366))),
    CONSTRAINT tasks_check CHECK ((owner_id <> id)),
    CONSTRAINT tasks_direct_owner_key UNIQUE (tenant_id, project_id, id, owner_id),
    CONSTRAINT tasks_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT tasks_tenant_id_project_id_id_fkey FOREIGN KEY (tenant_id, project_id, id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT tasks_tenant_id_project_id_owner_id_fkey FOREIGN KEY (tenant_id, project_id, owner_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE cross_project_plan_date_rules (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    target_project_id text NOT NULL,
    target_root_record_id uuid NOT NULL,
    target_record_id uuid NOT NULL,
    target_node_id text DEFAULT ''::text NOT NULL,
    source_project_id text NOT NULL,
    source_root_record_id uuid NOT NULL,
    source_record_id uuid NOT NULL,
    source_node_id text DEFAULT ''::text NOT NULL,
    source_date text NOT NULL,
    target_date text NOT NULL,
    offset_workdays integer NOT NULL,
    mutation_stamp uuid DEFAULT gen_random_uuid() NOT NULL,
    source_task_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (source_node_id = ''::text) THEN source_record_id
    ELSE NULL::uuid
END) STORED,
    target_task_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (target_node_id = ''::text) THEN target_record_id
    ELSE NULL::uuid
END) STORED,
    CONSTRAINT cross_project_plan_date_rules_check CHECK ((target_project_id <> source_project_id)),
    CONSTRAINT cross_project_plan_date_rules_check1 CHECK (((target_node_id = ''::text) OR (target_record_id = target_root_record_id))),
    CONSTRAINT cross_project_plan_date_rules_check2 CHECK (((source_node_id = ''::text) OR (source_record_id = source_root_record_id))),
    CONSTRAINT cross_project_plan_date_rules_offset_workdays_check CHECK (((offset_workdays >= '-366'::integer) AND (offset_workdays <= 366))),
    CONSTRAINT cross_project_plan_date_rules_source_date_check CHECK ((source_date = ANY (ARRAY['start'::text, 'finish'::text]))),
    CONSTRAINT cross_project_plan_date_rules_target_date_check CHECK ((target_date = ANY (ARRAY['start'::text, 'finish'::text]))),
    CONSTRAINT cross_project_plan_date_rules_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT cross_project_plan_date_rules_tenant_id_target_project_id_t_key UNIQUE (tenant_id, target_project_id, target_record_id, target_node_id, source_project_id, source_record_id, source_node_id, source_date, target_date),
    CONSTRAINT cross_project_plan_date_rule_tenant_id_source_project_id__fkey1 FOREIGN KEY (tenant_id, source_project_id, source_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_date_rule_tenant_id_source_project_id__fkey2 FOREIGN KEY (tenant_id, source_project_id, source_task_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_date_rule_tenant_id_target_project_id__fkey1 FOREIGN KEY (tenant_id, target_project_id, target_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_date_rule_tenant_id_target_project_id__fkey2 FOREIGN KEY (tenant_id, target_project_id, target_task_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_date_rules_tenant_id_source_project_id__fkey FOREIGN KEY (tenant_id, source_project_id, source_root_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_date_rules_tenant_id_target_project_id__fkey FOREIGN KEY (tenant_id, target_project_id, target_root_record_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE cross_project_plan_dependencies (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    target_project_id text NOT NULL,
    target_root_record_id uuid NOT NULL,
    target_record_id uuid NOT NULL,
    target_node_id text DEFAULT ''::text NOT NULL,
    predecessor_project_id text NOT NULL,
    predecessor_root_record_id uuid NOT NULL,
    predecessor_record_id uuid NOT NULL,
    predecessor_node_id text DEFAULT ''::text NOT NULL,
    kind text NOT NULL,
    schedule_linked boolean DEFAULT false NOT NULL,
    mutation_stamp uuid DEFAULT gen_random_uuid() NOT NULL,
    predecessor_task_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (predecessor_node_id = ''::text) THEN predecessor_record_id
    ELSE NULL::uuid
END) STORED,
    target_task_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (target_node_id = ''::text) THEN target_record_id
    ELSE NULL::uuid
END) STORED,
    CONSTRAINT cross_project_plan_dependencies_check CHECK ((target_project_id <> predecessor_project_id)),
    CONSTRAINT cross_project_plan_dependencies_check1 CHECK (((target_node_id = ''::text) OR (target_record_id = target_root_record_id))),
    CONSTRAINT cross_project_plan_dependencies_check2 CHECK (((predecessor_node_id = ''::text) OR (predecessor_record_id = predecessor_root_record_id))),
    CONSTRAINT cross_project_plan_dependencies_kind CHECK ((kind = ANY (ARRAY['finish_to_start'::text, 'finish_to_finish'::text]))),
    CONSTRAINT cross_project_plan_dependenci_tenant_id_target_project_id_t_key UNIQUE (tenant_id, target_project_id, target_record_id, target_node_id, predecessor_project_id, predecessor_record_id, predecessor_node_id),
    CONSTRAINT cross_project_plan_dependencies_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT cross_project_plan_dependenc_tenant_id_predecessor_projec_fkey1 FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_dependenc_tenant_id_predecessor_projec_fkey2 FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_task_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_dependenc_tenant_id_target_project_id__fkey1 FOREIGN KEY (tenant_id, target_project_id, target_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_dependenc_tenant_id_target_project_id__fkey2 FOREIGN KEY (tenant_id, target_project_id, target_task_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_dependenci_tenant_id_predecessor_projec_fkey FOREIGN KEY (tenant_id, predecessor_project_id, predecessor_root_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT cross_project_plan_dependenci_tenant_id_target_project_id__fkey FOREIGN KEY (tenant_id, target_project_id, target_root_record_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE cross_project_plan_schedule_applications (
    tenant_id text NOT NULL,
    id text NOT NULL,
    actor_member_id text NOT NULL,
    initiating_project_id text NOT NULL,
    receipt jsonb NOT NULL,
    undo_result jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    undone_at timestamp with time zone,
    CONSTRAINT cross_project_plan_schedule_applications_check CHECK (((undone_at IS NULL) = (undo_result IS NULL))),
    CONSTRAINT cross_project_plan_schedule_applications_receipt_check CHECK ((jsonb_typeof(receipt) = 'object'::text)),
    CONSTRAINT cross_project_plan_schedule_applications_undo_result_check CHECK ((jsonb_typeof(undo_result) = 'object'::text)),
    CONSTRAINT cross_project_plan_schedule_applications_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT cross_project_plan_schedule_applications_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE,
    CONSTRAINT cross_project_plan_schedule_applications_initiating_project_fk FOREIGN KEY (tenant_id, initiating_project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE event_outbox (
    "position" bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME event_outbox_position_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    event_id text NOT NULL,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    event_type text NOT NULL,
    schema_version integer NOT NULL,
    payload jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL,
    customer_visible boolean DEFAULT true NOT NULL,
    customer_payload jsonb,
    cross_space_authorizations_captured boolean DEFAULT false NOT NULL,
    CONSTRAINT event_outbox_customer_payload_check CHECK (((customer_payload IS NULL) OR (jsonb_typeof(customer_payload) = 'object'::text))),
    CONSTRAINT event_outbox_schema_version_check CHECK ((schema_version > 0)),
    CONSTRAINT event_outbox_event_id_key UNIQUE (event_id),
    CONSTRAINT event_outbox_pkey PRIMARY KEY ("position"),
    CONSTRAINT event_outbox_tenant_id_project_id_event_id_fkey FOREIGN KEY (tenant_id, project_id, event_id) REFERENCES audit_events(tenant_id, project_id, id)
);

CREATE TABLE cross_space_event_authorizations (
    event_id text NOT NULL,
    installation_id text NOT NULL,
    source_authorization_id bigint NOT NULL,
    target_authorization_id bigint NOT NULL,
    CONSTRAINT cross_space_event_authorizations_check CHECK ((source_authorization_id <> target_authorization_id)),
    CONSTRAINT cross_space_event_authorizations_source_authorization_id_check CHECK ((source_authorization_id > 0)),
    CONSTRAINT cross_space_event_authorizations_target_authorization_id_check CHECK ((target_authorization_id > 0)),
    CONSTRAINT cross_space_event_authorizations_pkey PRIMARY KEY (event_id, installation_id),
    CONSTRAINT cross_space_event_authorizations_event_id_fkey FOREIGN KEY (event_id) REFERENCES event_outbox(event_id) ON DELETE CASCADE
);

CREATE TABLE cross_space_relations (
    tenant_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    reverse_name text NOT NULL,
    source_space_id text NOT NULL,
    source_type_id text NOT NULL,
    source_workflow_ids text[] DEFAULT '{}'::text[] NOT NULL,
    target_space_id text NOT NULL,
    target_type_id text NOT NULL,
    target_workflow_ids text[] DEFAULT '{}'::text[] NOT NULL,
    source_max integer,
    target_max integer,
    state text NOT NULL,
    revision bigint NOT NULL,
    source_project_id text NOT NULL,
    target_project_id text NOT NULL,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    CONSTRAINT cross_space_relations_check CHECK ((source_space_id <> target_space_id)),
    CONSTRAINT cross_space_relations_name_check CHECK (((length(btrim(name)) >= 1) AND (length(btrim(name)) <= 120))),
    CONSTRAINT cross_space_relations_reverse_name_check CHECK (((length(btrim(reverse_name)) >= 1) AND (length(btrim(reverse_name)) <= 120))),
    CONSTRAINT cross_space_relations_revision_check CHECK ((revision > 0)),
    CONSTRAINT cross_space_relations_source_max_check CHECK (((source_max >= 1) AND (source_max <= 10000))),
    CONSTRAINT cross_space_relations_source_workflow_ids_check CHECK (((cardinality(source_workflow_ids) <= 80) AND (array_position(source_workflow_ids, NULL::text) IS NULL))),
    CONSTRAINT cross_space_relations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'active'::text, 'revoked'::text]))),
    CONSTRAINT cross_space_relations_target_max_check CHECK (((target_max >= 1) AND (target_max <= 10000))),
    CONSTRAINT cross_space_relations_target_workflow_ids_check CHECK (((cardinality(target_workflow_ids) <= 80) AND (array_position(target_workflow_ids, NULL::text) IS NULL))),
    CONSTRAINT cross_space_relations_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT cross_space_relations_tenant_id_id_source_space_id_source_t_key UNIQUE (tenant_id, id, source_space_id, source_type_id, target_space_id, target_type_id),
    CONSTRAINT cross_space_relations_tenant_id_source_space_id_fkey FOREIGN KEY (tenant_id, source_space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT cross_space_relations_tenant_id_source_space_id_source_pro_fkey FOREIGN KEY (tenant_id, source_space_id, source_project_id) REFERENCES projects(tenant_id, space_id, id),
    CONSTRAINT cross_space_relations_tenant_id_target_space_id_fkey FOREIGN KEY (tenant_id, target_space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT cross_space_relations_tenant_id_target_space_id_target_pro_fkey FOREIGN KEY (tenant_id, target_space_id, target_project_id) REFERENCES projects(tenant_id, space_id, id)
);

CREATE TABLE cross_space_flow_directions (
    tenant_id text NOT NULL,
    relation_id text NOT NULL,
    direction text NOT NULL,
    grant_revision bigint DEFAULT 0 NOT NULL,
    grant_enabled boolean DEFAULT false NOT NULL,
    grant_workflow_ids text[] DEFAULT '{}'::text[] NOT NULL,
    grant_workflows jsonb DEFAULT '[]'::jsonb NOT NULL,
    rule_revision bigint DEFAULT 0 NOT NULL,
    rule_grant_revision bigint DEFAULT 0 NOT NULL,
    rule_enabled boolean DEFAULT false NOT NULL,
    rules jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT cross_space_flow_directions_check CHECK ((jsonb_array_length(grant_workflows) = cardinality(grant_workflow_ids))),
    CONSTRAINT cross_space_flow_directions_check1 CHECK (((NOT grant_enabled) OR ((grant_revision > 0) AND (cardinality(grant_workflow_ids) > 0)))),
    CONSTRAINT cross_space_flow_directions_check2 CHECK (((NOT rule_enabled) OR ((rule_revision > 0) AND (rule_grant_revision > 0) AND (jsonb_array_length(rules) > 0)))),
    CONSTRAINT cross_space_flow_directions_check3 CHECK ((rule_grant_revision <= grant_revision)),
    CONSTRAINT cross_space_flow_directions_direction_check CHECK ((direction = ANY (ARRAY['source_to_target'::text, 'target_to_source'::text]))),
    CONSTRAINT cross_space_flow_directions_grant_revision_check CHECK ((grant_revision >= 0)),
    CONSTRAINT cross_space_flow_directions_grant_workflow_ids_check CHECK (((cardinality(grant_workflow_ids) <= 80) AND (array_position(grant_workflow_ids, NULL::text) IS NULL))),
    CONSTRAINT cross_space_flow_directions_grant_workflows_check CHECK ((jsonb_typeof(grant_workflows) = 'array'::text)),
    CONSTRAINT cross_space_flow_directions_rule_grant_revision_check CHECK ((rule_grant_revision >= 0)),
    CONSTRAINT cross_space_flow_directions_rule_revision_check CHECK ((rule_revision >= 0)),
    CONSTRAINT cross_space_flow_directions_rules_check CHECK ((jsonb_typeof(rules) = 'array'::text)),
    CONSTRAINT cross_space_flow_directions_rules_check1 CHECK ((jsonb_array_length(rules) <= 80)),
    CONSTRAINT cross_space_flow_directions_pkey PRIMARY KEY (tenant_id, relation_id, direction),
    CONSTRAINT cross_space_flow_directions_tenant_id_relation_id_fkey FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations(tenant_id, id)
);

CREATE TABLE cross_space_node_sync_directions (
    tenant_id text NOT NULL,
    relation_id text NOT NULL,
    direction text NOT NULL,
    grant_revision bigint DEFAULT 0 NOT NULL,
    grant_enabled boolean DEFAULT false NOT NULL,
    grant_nodes jsonb DEFAULT '[]'::jsonb NOT NULL,
    rule_revision bigint DEFAULT 0 NOT NULL,
    rule_grant_revision bigint DEFAULT 0 NOT NULL,
    rule_enabled boolean DEFAULT false NOT NULL,
    rules jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT cross_space_node_sync_directions_check CHECK (((NOT grant_enabled) OR ((grant_revision > 0) AND (jsonb_array_length(grant_nodes) > 0)))),
    CONSTRAINT cross_space_node_sync_directions_check1 CHECK (((NOT rule_enabled) OR ((rule_revision > 0) AND (rule_grant_revision > 0) AND (jsonb_array_length(rules) > 0)))),
    CONSTRAINT cross_space_node_sync_directions_check2 CHECK ((rule_grant_revision <= grant_revision)),
    CONSTRAINT cross_space_node_sync_directions_direction_check CHECK ((direction = ANY (ARRAY['source_to_target'::text, 'target_to_source'::text]))),
    CONSTRAINT cross_space_node_sync_directions_grant_nodes_check CHECK ((jsonb_typeof(grant_nodes) = 'array'::text)),
    CONSTRAINT cross_space_node_sync_directions_grant_nodes_check1 CHECK ((jsonb_array_length(grant_nodes) <= 80)),
    CONSTRAINT cross_space_node_sync_directions_grant_revision_check CHECK ((grant_revision >= 0)),
    CONSTRAINT cross_space_node_sync_directions_rule_grant_revision_check CHECK ((rule_grant_revision >= 0)),
    CONSTRAINT cross_space_node_sync_directions_rule_revision_check CHECK ((rule_revision >= 0)),
    CONSTRAINT cross_space_node_sync_directions_rules_check CHECK ((jsonb_typeof(rules) = 'array'::text)),
    CONSTRAINT cross_space_node_sync_directions_rules_check1 CHECK ((jsonb_array_length(rules) <= 80)),
    CONSTRAINT cross_space_node_sync_directions_pkey PRIMARY KEY (tenant_id, relation_id, direction),
    CONSTRAINT cross_space_node_sync_directions_tenant_id_relation_id_fkey FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations(tenant_id, id)
);

CREATE TABLE cross_space_record_links (
    tenant_id text NOT NULL,
    id text NOT NULL,
    relation_id text NOT NULL,
    source_space_id text NOT NULL,
    source_project_id text NOT NULL,
    source_type_id text NOT NULL,
    source_record_id uuid NOT NULL,
    target_space_id text NOT NULL,
    target_project_id text NOT NULL,
    target_type_id text NOT NULL,
    target_record_id uuid NOT NULL,
    CONSTRAINT cross_space_record_links_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT cross_space_record_links_tenant_id_relation_id_source_proje_key UNIQUE (tenant_id, relation_id, source_project_id, source_record_id, target_project_id, target_record_id),
    CONSTRAINT cross_space_record_links_tenant_id_relation_id_source_spac_fkey FOREIGN KEY (tenant_id, relation_id, source_space_id, source_type_id, target_space_id, target_type_id) REFERENCES cross_space_relations(tenant_id, id, source_space_id, source_type_id, target_space_id, target_type_id),
    CONSTRAINT cross_space_record_links_tenant_id_source_project_id_sourc_fkey FOREIGN KEY (tenant_id, source_project_id, source_type_id, source_record_id) REFERENCES records(tenant_id, project_id, type_id, id),
    CONSTRAINT cross_space_record_links_tenant_id_source_space_id_source__fkey FOREIGN KEY (tenant_id, source_space_id, source_project_id) REFERENCES projects(tenant_id, space_id, id),
    CONSTRAINT cross_space_record_links_tenant_id_target_project_id_targe_fkey FOREIGN KEY (tenant_id, target_project_id, target_type_id, target_record_id) REFERENCES records(tenant_id, project_id, type_id, id),
    CONSTRAINT cross_space_record_links_tenant_id_target_space_id_target__fkey FOREIGN KEY (tenant_id, target_space_id, target_project_id) REFERENCES projects(tenant_id, space_id, id)
);

CREATE TABLE cross_space_sync_directions (
    tenant_id text NOT NULL,
    relation_id text NOT NULL,
    direction text NOT NULL,
    grant_revision bigint DEFAULT 0 NOT NULL,
    grant_enabled boolean DEFAULT false NOT NULL,
    grant_workflow_ids text[] DEFAULT '{}'::text[] NOT NULL,
    grant_fields jsonb DEFAULT '[]'::jsonb NOT NULL,
    rule_revision bigint DEFAULT 0 NOT NULL,
    rule_grant_revision bigint DEFAULT 0 NOT NULL,
    rule_enabled boolean DEFAULT false NOT NULL,
    rule_mappings jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT cross_space_sync_directions_check CHECK (((jsonb_array_length(grant_fields) <= 80) AND (jsonb_array_length(rule_mappings) <= 80))),
    CONSTRAINT cross_space_sync_directions_check1 CHECK (((NOT grant_enabled) OR ((grant_revision > 0) AND (cardinality(grant_workflow_ids) > 0) AND (jsonb_array_length(grant_fields) > 0)))),
    CONSTRAINT cross_space_sync_directions_check2 CHECK (((NOT rule_enabled) OR ((rule_revision > 0) AND (rule_grant_revision > 0) AND (jsonb_array_length(rule_mappings) > 0)))),
    CONSTRAINT cross_space_sync_directions_check3 CHECK ((rule_grant_revision <= grant_revision)),
    CONSTRAINT cross_space_sync_directions_direction_check CHECK ((direction = ANY (ARRAY['source_to_target'::text, 'target_to_source'::text]))),
    CONSTRAINT cross_space_sync_directions_grant_fields_check CHECK ((jsonb_typeof(grant_fields) = 'array'::text)),
    CONSTRAINT cross_space_sync_directions_grant_revision_check CHECK ((grant_revision >= 0)),
    CONSTRAINT cross_space_sync_directions_grant_workflow_ids_check CHECK (((cardinality(grant_workflow_ids) <= 80) AND (array_position(grant_workflow_ids, NULL::text) IS NULL))),
    CONSTRAINT cross_space_sync_directions_rule_grant_revision_check CHECK ((rule_grant_revision >= 0)),
    CONSTRAINT cross_space_sync_directions_rule_mappings_check CHECK ((jsonb_typeof(rule_mappings) = 'array'::text)),
    CONSTRAINT cross_space_sync_directions_rule_revision_check CHECK ((rule_revision >= 0)),
    CONSTRAINT cross_space_sync_directions_pkey PRIMARY KEY (tenant_id, relation_id, direction),
    CONSTRAINT cross_space_sync_directions_tenant_id_relation_id_fkey FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations(tenant_id, id)
);

CREATE TABLE cross_space_sync_jobs (
    tenant_id text NOT NULL,
    id text DEFAULT (gen_random_uuid())::text NOT NULL,
    source_event_id text,
    relation_id text NOT NULL,
    direction text NOT NULL,
    grant_revision bigint NOT NULL,
    rule_revision bigint NOT NULL,
    source_definition_revision bigint NOT NULL,
    target_definition_revision bigint NOT NULL,
    edge_id text NOT NULL,
    source_project_id text NOT NULL,
    source_record_id uuid NOT NULL,
    source_revision bigint NOT NULL,
    target_project_id text NOT NULL,
    target_record_id uuid NOT NULL,
    target_revision bigint NOT NULL,
    field_ids text[] NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    code text DEFAULT ''::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    workflow_rule_id text DEFAULT ''::text NOT NULL,
    target_node_attempt integer DEFAULT 0 NOT NULL,
    target_node_id text DEFAULT ''::text NOT NULL,
    target_event_id text,
    node_sync jsonb,
    CONSTRAINT cross_space_sync_job_record_id_versions CHECK (((NOT (uuid_extract_version(source_record_id) IS DISTINCT FROM (7)::smallint)) AND (NOT (uuid_extract_version(target_record_id) IS DISTINCT FROM (7)::smallint)))),
    CONSTRAINT cross_space_sync_jobs_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT cross_space_sync_jobs_check CHECK ((source_project_id <> target_project_id)),
    CONSTRAINT cross_space_sync_jobs_check1 CHECK (((status = 'pending'::text) = (finished_at IS NULL))),
    CONSTRAINT cross_space_sync_jobs_code_check CHECK ((length(code) <= 80)),
    CONSTRAINT cross_space_sync_jobs_direction CHECK ((direction = ANY (ARRAY['source_to_target'::text, 'target_to_source'::text]))),
    CONSTRAINT cross_space_sync_jobs_event_anchor CHECK ((((source_event_id IS NOT NULL) AND (target_event_id IS NULL)) OR ((source_event_id IS NULL) AND (target_event_id IS NOT NULL) AND (target_node_attempt > 0)))),
    CONSTRAINT cross_space_sync_jobs_grant_revision_check CHECK ((grant_revision > 0)),
    CONSTRAINT cross_space_sync_jobs_node_assignment CHECK (((node_sync IS NULL) OR ((source_event_id IS NOT NULL) AND (target_event_id IS NULL) AND (workflow_rule_id <> ''::text) AND (target_node_id = ''::text) AND (target_node_attempt = 0) AND (jsonb_typeof(node_sync) = 'object'::text) AND COALESCE((jsonb_typeof((node_sync -> 'source'::text)) = 'object'::text), false) AND COALESCE((jsonb_typeof((node_sync -> 'target'::text)) = 'object'::text), false) AND ((COALESCE((node_sync #>> '{source,memberDigest}'::text[]), ''::text) COLLATE "C") ~ '^[0-9a-f]{64}$'::text) AND ((COALESCE((node_sync #>> '{target,memberDigest}'::text[]), ''::text) COLLATE "C") ~ '^[0-9a-f]{64}$'::text)))),
    CONSTRAINT cross_space_sync_jobs_node_target CHECK ((((target_node_id = ''::text) AND (target_node_attempt = 0)) OR ((workflow_rule_id <> ''::text) AND (target_node_attempt > 0) AND ((target_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)))),
    CONSTRAINT cross_space_sync_jobs_rule_revision_check CHECK ((rule_revision > 0)),
    CONSTRAINT cross_space_sync_jobs_source_definition_revision_check CHECK ((source_definition_revision > 0)),
    CONSTRAINT cross_space_sync_jobs_source_revision_check CHECK ((source_revision > 0)),
    CONSTRAINT cross_space_sync_jobs_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'succeeded'::text, 'skipped'::text, 'failed'::text]))),
    CONSTRAINT cross_space_sync_jobs_target_definition_revision_check CHECK ((target_definition_revision > 0)),
    CONSTRAINT cross_space_sync_jobs_target_revision_check CHECK ((target_revision > 0)),
    CONSTRAINT cross_space_sync_jobs_work_kind CHECK ((((workflow_rule_id = ''::text) AND ((cardinality(field_ids) >= 1) AND (cardinality(field_ids) <= 80)) AND (array_position(field_ids, NULL::text) IS NULL)) OR (((workflow_rule_id COLLATE "C") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text) AND (cardinality(field_ids) = 0)))),
    CONSTRAINT cross_space_sync_jobs_event_edge_rule_key UNIQUE (tenant_id, source_event_id, edge_id, direction, workflow_rule_id),
    CONSTRAINT cross_space_sync_jobs_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT cross_space_sync_jobs_tenant_id_target_project_id_target_re_key UNIQUE (tenant_id, target_project_id, target_record_id, id),
    CONSTRAINT cross_space_sync_jobs_relation_fk FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations(tenant_id, id),
    CONSTRAINT cross_space_sync_jobs_target_event_fk FOREIGN KEY (tenant_id, target_project_id, target_event_id) REFERENCES audit_events(tenant_id, project_id, id),
    CONSTRAINT cross_space_sync_jobs_tenant_id_source_project_id_source_e_fkey FOREIGN KEY (tenant_id, source_project_id, source_event_id) REFERENCES audit_events(tenant_id, project_id, id)
);

CREATE TABLE message_offsets (
    consumer text NOT NULL COLLATE pg_catalog."C",
    cluster_id text NOT NULL COLLATE pg_catalog."C",
    topic_id uuid NOT NULL,
    group_id text NOT NULL COLLATE pg_catalog."C",
    partition integer NOT NULL,
    next_offset bigint NOT NULL,
    updated_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    CONSTRAINT message_offsets_cluster_id_check CHECK (((cluster_id ~ '^[A-Za-z0-9._-]{1,249}$'::text) AND (cluster_id <> ALL (ARRAY['.'::text, '..'::text])))),
    CONSTRAINT message_offsets_group_id_check CHECK (((octet_length(group_id) >= 1) AND (octet_length(group_id) <= 512) AND (btrim(group_id) <> ''::text))),
    CONSTRAINT message_offsets_next_offset_check CHECK ((next_offset >= 0)),
    CONSTRAINT message_offsets_partition_check CHECK ((partition >= 0)),
    CONSTRAINT message_offsets_topic_id_check CHECK ((topic_id <> '00000000-0000-0000-0000-000000000000'::uuid)),
    CONSTRAINT message_offsets_pkey PRIMARY KEY (consumer, cluster_id, topic_id, group_id, partition)
);

CREATE TABLE event_log_streams (
    tenant_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    last_sequence bigint NOT NULL,
    CONSTRAINT event_log_streams_last_sequence_check CHECK ((last_sequence >= 0)),
    CONSTRAINT event_log_streams_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['project'::text, 'space'::text]))),
    CONSTRAINT event_log_streams_pkey PRIMARY KEY (tenant_id, scope_kind, scope_id)
);

CREATE TABLE event_log_positions (
    tenant_id text NOT NULL,
    scope_kind text NOT NULL,
    scope_id text NOT NULL,
    stream_sequence bigint NOT NULL,
    event_id text NOT NULL,
    event_type text NOT NULL,
    occurred_at timestamp with time zone NOT NULL,
    outbox_position bigint,
    CONSTRAINT event_log_positions_outbox_position_check CHECK ((outbox_position > 0)),
    CONSTRAINT event_log_positions_stream_sequence_check CHECK ((stream_sequence > 0)),
    CONSTRAINT event_log_positions_pkey PRIMARY KEY (tenant_id, scope_kind, scope_id, stream_sequence),
    CONSTRAINT event_log_positions_scope_kind_event_id_key UNIQUE (scope_kind, event_id),
    CONSTRAINT event_log_positions_stream_fkey FOREIGN KEY (tenant_id, scope_kind, scope_id) REFERENCES event_log_streams(tenant_id, scope_kind, scope_id)
);

CREATE TABLE event_subscriptions (
    tenant_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    installation_id text NOT NULL,
    authorization_id bigint NOT NULL,
    event_types text[] NOT NULL,
    endpoint_url text,
    signing_seed bytea,
    cursor_key bytea NOT NULL,
    start_sequence bigint NOT NULL,
    state text NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    activated_at timestamp with time zone,
    revoked_at timestamp with time zone,
    CONSTRAINT event_subscriptions_authorization_id_check CHECK ((authorization_id > 0)),
    CONSTRAINT event_subscriptions_check CHECK (((state = 'revoked'::text) = (revoked_at IS NOT NULL))),
    CONSTRAINT event_subscriptions_check1 CHECK (((state = 'revoked'::text) OR ((endpoint_url IS NULL) = (signing_seed IS NULL)))),
    CONSTRAINT event_subscriptions_check2 CHECK (((state <> 'revoked'::text) OR (signing_seed IS NULL))),
    CONSTRAINT event_subscriptions_check3 CHECK (((state <> 'active'::text) OR (activated_at IS NOT NULL))),
    CONSTRAINT event_subscriptions_check4 CHECK (((state <> 'pending_verification'::text) OR ((activated_at IS NULL) AND (endpoint_url IS NOT NULL) AND (start_sequence = 0)))),
    CONSTRAINT event_subscriptions_cursor_key_check CHECK ((octet_length(cursor_key) = 32)),
    CONSTRAINT event_subscriptions_endpoint_url_check CHECK (((char_length(endpoint_url) >= 1) AND (char_length(endpoint_url) <= 2048))),
    CONSTRAINT event_subscriptions_event_types_check CHECK (((cardinality(event_types) >= 1) AND (cardinality(event_types) <= 32) AND (array_position(event_types, NULL::text) IS NULL))),
    CONSTRAINT event_subscriptions_signing_seed_check CHECK ((octet_length(signing_seed) = 32)),
    CONSTRAINT event_subscriptions_start_sequence_check CHECK ((start_sequence >= 0)),
    CONSTRAINT event_subscriptions_state_check CHECK ((state = ANY (ARRAY['active'::text, 'pending_verification'::text, 'revoked'::text]))),
    CONSTRAINT event_subscriptions_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT event_subscriptions_tenant_id_installation_id_fkey FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations(tenant_id, id),
    CONSTRAINT event_subscriptions_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE event_webhook_deliveries (
    tenant_id text NOT NULL,
    subscription_id text NOT NULL,
    id text NOT NULL,
    event_id text NOT NULL,
    event_type text NOT NULL,
    outbox_position bigint NOT NULL,
    payload jsonb NOT NULL,
    occurred_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    status text NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    cycle_attempts integer DEFAULT 0 NOT NULL,
    deadline_at timestamp with time zone,
    next_attempt_at timestamp with time zone,
    last_due_at timestamptz,
    last_attempt_at timestamp with time zone,
    lease_expires_at timestamp with time zone,
    lease_token text,
    finished_at timestamp with time zone,
    last_status_code integer,
    failure_reason text DEFAULT ''::text NOT NULL,
    CONSTRAINT event_webhook_deliveries_attempt_count_check CHECK ((attempt_count >= 0)),
    CONSTRAINT event_webhook_deliveries_check CHECK (((cycle_attempts >= 0) AND (cycle_attempts <= attempt_count))),
    CONSTRAINT event_webhook_deliveries_check1 CHECK (((status = ANY (ARRAY['pending'::text, 'retrying'::text])) = (next_attempt_at IS NOT NULL))),
    CONSTRAINT event_webhook_deliveries_check2 CHECK (((status = 'leased'::text) = (lease_expires_at IS NOT NULL))),
    CONSTRAINT event_webhook_deliveries_check3 CHECK (((status = 'leased'::text) = (lease_token IS NOT NULL))),
    CONSTRAINT event_webhook_deliveries_check4 CHECK (((status = ANY (ARRAY['delivered'::text, 'failed'::text, 'canceled'::text])) = (finished_at IS NOT NULL))),
    CONSTRAINT event_webhook_deliveries_failure_reason_check CHECK ((failure_reason = ANY (ARRAY[''::text, 'network_error'::text, 'timeout'::text, 'unsafe_endpoint'::text, 'signing_unavailable'::text, 'delivery_error'::text, 'http_status'::text, 'retry_window_exhausted'::text, 'authorization_revoked'::text]))),
    CONSTRAINT event_webhook_deliveries_last_status_code_check CHECK (((last_status_code >= 100) AND (last_status_code <= 599))),
    CONSTRAINT event_webhook_deliveries_outbox_position_check CHECK ((outbox_position > 0)),
    CONSTRAINT event_webhook_deliveries_payload_check CHECK ((jsonb_typeof(payload) = 'object'::text)),
    CONSTRAINT event_webhook_deliveries_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'leased'::text, 'retrying'::text, 'delivered'::text, 'failed'::text, 'canceled'::text]))),
    CONSTRAINT webhook_delivery_attempt_metadata CHECK (((attempt_count > 0) = (last_attempt_at IS NOT NULL))),
    CONSTRAINT webhook_delivery_cycle_deadline CHECK (((cycle_attempts > 0) = (deadline_at IS NOT NULL))),
    CONSTRAINT webhook_delivery_status_cycle CHECK (((status = 'canceled'::text) OR ((status = 'pending'::text) = (cycle_attempts = 0)))),
    CONSTRAINT event_webhook_deliveries_pkey PRIMARY KEY (tenant_id, subscription_id, id),
    CONSTRAINT event_webhook_deliveries_tenant_id_subscription_id_event_id_key UNIQUE (tenant_id, subscription_id, event_id),
    CONSTRAINT event_webhook_deliveries_tenant_id_subscription_id_outbox_p_key UNIQUE (tenant_id, subscription_id, outbox_position),
    CONSTRAINT event_webhook_deliveries_tenant_id_subscription_id_fkey FOREIGN KEY (tenant_id, subscription_id) REFERENCES event_subscriptions(tenant_id, id)
);

CREATE TABLE event_webhook_dispatch_progress (
    tenant_id text NOT NULL,
    subscription_id text NOT NULL,
    "position" bigint NOT NULL,
    scanned_at timestamp with time zone NOT NULL,
    CONSTRAINT event_webhook_dispatch_progress_position_check CHECK (("position" >= 0)),
    CONSTRAINT event_webhook_dispatch_progress_pkey PRIMARY KEY (tenant_id, subscription_id),
    CONSTRAINT event_webhook_dispatch_progress_tenant_id_subscription_id_fkey FOREIGN KEY (tenant_id, subscription_id) REFERENCES event_subscriptions(tenant_id, id)
);

CREATE TABLE field_defs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    id text NOT NULL,
    key text NOT NULL,
    name text NOT NULL,
    help_text text,
    kind text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    required boolean DEFAULT false NOT NULL,
    read_role_ids text[] DEFAULT '{}'::text[] NOT NULL,
    write_role_ids text[] DEFAULT '{}'::text[] NOT NULL,
    read_group_ids text[] DEFAULT '{}'::text[] NOT NULL,
    write_group_ids text[] DEFAULT '{}'::text[] NOT NULL,
    compound_children jsonb,
    compound_layout text,
    formula jsonb,
    help_links jsonb,
    number_format jsonb,
    CONSTRAINT field_defs_help_links_check CHECK (
CASE
    WHEN (help_links IS NULL) THEN true
    WHEN (jsonb_typeof(help_links) = 'array'::text) THEN (((jsonb_array_length(help_links) >= 1) AND (jsonb_array_length(help_links) <= 8)) AND (jsonb_array_length(help_links) = jsonb_array_length(jsonb_path_query_array(help_links, 'strict $[*]?(@.type() == "object" && @.label.type() == "string" && @.url.type() == "string" && @.label != "" && @.url != "")'::jsonpath))))
    ELSE false
END),
    CONSTRAINT field_defs_help_text_check CHECK (help_text = btrim(help_text) AND char_length(help_text) BETWEEN 1 AND 500),
    CONSTRAINT field_defs_compound_shape_check CHECK (
CASE
    WHEN (kind <> 'compound'::text) THEN ((compound_children IS NULL) AND (compound_layout IS NULL))
    WHEN (jsonb_typeof(compound_children) = 'array'::text) THEN ((jsonb_array_length(compound_children) >= 1) AND (jsonb_array_length(compound_children) <= 16) AND COALESCE((compound_layout = ANY (ARRAY['list'::text, 'form'::text])), false))
    ELSE false
END),
    CONSTRAINT field_defs_formula_shape_check CHECK (
CASE
    WHEN (kind <> 'formula'::text) THEN (formula IS NULL)
    ELSE (COALESCE((jsonb_typeof(formula) = 'object'::text), false) AND (NOT required) AND (cardinality(write_role_ids) = 0) AND (cardinality(write_group_ids) = 0))
END),
    CONSTRAINT field_defs_kind_check CHECK ((kind = ANY (ARRAY['text'::text, 'number'::text, 'select'::text, 'boolean'::text, 'multi_select'::text, 'date'::text, 'date_range'::text, 'percentage'::text, 'url'::text, 'member'::text, 'multi_member'::text, 'rich_text'::text, 'tags'::text, 'attachment'::text, 'compound'::text, 'formula'::text]))),
    CONSTRAINT field_defs_read_group_ids_check CHECK (((cardinality(read_group_ids) <= 80) AND (array_position(read_group_ids, NULL::text) IS NULL))),
    CONSTRAINT field_defs_read_role_ids_check CHECK (((cardinality(read_role_ids) <= 80) AND (array_position(read_role_ids, NULL::text) IS NULL))),
    CONSTRAINT field_defs_write_group_ids_check CHECK (((cardinality(write_group_ids) <= 80) AND (array_position(write_group_ids, NULL::text) IS NULL))),
    CONSTRAINT field_defs_write_role_ids_check CHECK (((cardinality(write_role_ids) <= 80) AND (array_position(write_role_ids, NULL::text) IS NULL))),
    CONSTRAINT field_defs_pkey PRIMARY KEY (tenant_id, project_id, type_id, id),
    CONSTRAINT field_defs_tenant_id_project_id_type_id_key_key UNIQUE (tenant_id, project_id, type_id, key),
    CONSTRAINT field_defs_tenant_id_project_id_type_id_fkey FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types(tenant_id, project_id, id),
    CONSTRAINT field_defs_number_format_check CHECK (
        CASE
            WHEN number_format IS NULL THEN true
            ELSE kind IN ('number', 'formula') AND jsonb_typeof(number_format) = 'object'
        END
    )
);

CREATE TABLE field_options (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    field_id text NOT NULL,
    id text NOT NULL,
    label text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    color text
    CONSTRAINT field_options_color_check CHECK (color ~ '^[a-z]{1,16}$'),
    disabled boolean NOT NULL DEFAULT false,
    parent_id text,
    CONSTRAINT field_options_pkey PRIMARY KEY (tenant_id, project_id, type_id, field_id, id),
    CONSTRAINT field_options_tenant_id_project_id_type_id_field_id_fkey FOREIGN KEY (tenant_id, project_id, type_id, field_id) REFERENCES field_defs(tenant_id, project_id, type_id, id),
    CONSTRAINT field_options_parent_id_check CHECK (
        parent_id IS NULL OR (parent_id ~ '^[A-Za-z0-9_.-]{1,128}$' AND parent_id <> id)
    )
);

CREATE TABLE idempotency_keys (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    member_id text,
    operation text NOT NULL,
    key text NOT NULL,
    request_hash bytea NOT NULL,
    response jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    installation_id text,
    record_id uuid,
    CONSTRAINT idempotency_keys_record_scope CHECK (
        CASE WHEN operation = 'create_record_comment'
            THEN record_id IS NOT NULL AND member_id IS NOT NULL
            ELSE record_id IS NULL
        END
    ),
    CONSTRAINT idempotency_keys_actor_identity CHECK (((member_id IS NULL) <> (installation_id IS NULL))),
    CONSTRAINT idempotency_keys_key_check CHECK (((length(key) >= 1) AND (length(key) <= 128))),
    CONSTRAINT idempotency_keys_installation_fk FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations(tenant_id, id),
    CONSTRAINT idempotency_keys_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT idempotency_keys_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    CONSTRAINT idempotency_keys_record_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE member_access_tokens (
    id uuid NOT NULL,
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    name text NOT NULL,
    digest bytea NOT NULL,
    issued_by_member_id text NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    expires_at timestamp with time zone,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    CONSTRAINT member_access_tokens_digest_check CHECK ((octet_length(digest) = 32)),
    CONSTRAINT member_access_tokens_name_check CHECK (((name = btrim(name)) AND (char_length(name) >= 1) AND (char_length(name) <= 80))),
    CONSTRAINT member_access_tokens_time_order CHECK ((((expires_at IS NULL) OR (expires_at > created_at)) AND ((revoked_at IS NULL) OR (revoked_at >= created_at)))),
    CONSTRAINT member_access_tokens_digest_key UNIQUE (digest),
    CONSTRAINT member_access_tokens_pkey PRIMARY KEY (id),
    CONSTRAINT member_access_tokens_tenant_id_issued_by_member_id_fkey FOREIGN KEY (tenant_id, issued_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT member_access_tokens_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE member_notifications (
    tenant_id text NOT NULL,
    id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    latest_at timestamp with time zone NOT NULL,
    latest_source_id text,
    merge_count integer DEFAULT 1 NOT NULL,
    action_seed bytea,
    read_at timestamp with time zone,
    CONSTRAINT member_notifications_id_check CHECK (((id COLLATE "C") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT member_notifications_action_seed_check CHECK (
        action_seed IS NULL OR (latest_source_id IS NOT NULL AND octet_length(action_seed) = 32)),
    CONSTRAINT member_notifications_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT member_notifications_tenant_id_id_recipient_member_id_kind_key UNIQUE (tenant_id, id, recipient_member_id, kind),
    CONSTRAINT member_notifications_tenant_id_recipient_member_id_fkey FOREIGN KEY (tenant_id, recipient_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT member_notifications_merge_check CHECK (
        latest_at >= created_at AND merge_count > 0
        AND ((latest_source_id IS NOT NULL) = (kind IN (
            'automation_work_item', 'followed_work_item',
            'work_item_assigned', 'work_item_node_assigned', 'work_item_due'
        )))
        AND (latest_source_id IS NOT NULL OR (merge_count = 1 AND latest_at = created_at))
    )
);

CREATE TABLE member_automation_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    run_origin_kind text GENERATED ALWAYS AS ('work_item'::text) STORED NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    notification_template jsonb NOT NULL,
    source_node_id text,
    source_node_attempt integer,
    source_flow_key text,
    source_flow_config_revision bigint,
    CONSTRAINT member_automation_notifications_kind_check CHECK ((kind = 'automation_work_item'::text)),
    CONSTRAINT member_automation_notifications_template_check CHECK ((jsonb_typeof(notification_template) = 'object'
        AND jsonb_typeof(notification_template->'title') = 'string'
        AND char_length(notification_template->>'title') BETWEEN 1 AND 500
        AND CASE WHEN notification_template ? 'paragraphs' THEN
            CASE WHEN jsonb_typeof(notification_template->'paragraphs') = 'array' THEN
                jsonb_array_length(notification_template->'paragraphs') BETWEEN 1 AND 20 ELSE false END ELSE true END
        AND CASE WHEN notification_template ? 'fields' THEN
            CASE WHEN jsonb_typeof(notification_template->'fields') = 'array' THEN
                jsonb_array_length(notification_template->'fields') BETWEEN 1 AND 20 ELSE false END ELSE true END) IS TRUE),
    CONSTRAINT member_automation_notifications_source_node_check CHECK (
        num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 0
        OR (num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 4
            AND (source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND source_node_attempt > 0 AND source_flow_config_revision >= 0)),
    CONSTRAINT member_automation_notifications_latest_source_key UNIQUE (tenant_id, notification_id, run_id),
    CONSTRAINT member_automation_notifications_pkey PRIMARY KEY (tenant_id, project_id, run_id, recipient_member_id),
    CONSTRAINT member_automation_notificatio_tenant_id_notification_id_re_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind) REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind),
    CONSTRAINT member_automation_notifications_run_fkey FOREIGN KEY (tenant_id, project_id, run_id, run_origin_kind)
        REFERENCES automation_runs(tenant_id, project_id, id, origin_kind)
);

CREATE TABLE record_comments (
    id uuid NOT NULL,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    author_member_id text,
    body text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    updated_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    parent_comment_id uuid,
    CONSTRAINT record_comments_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_comments_body_check CHECK (((octet_length(body) >= 1) AND (octet_length(body) <= 16000))),
    CONSTRAINT record_comments_check CHECK ((updated_at >= created_at)),
    CONSTRAINT record_comments_check1 CHECK (((deleted_at IS NOT NULL) OR (deleted_by_member_id IS NULL))),
    CONSTRAINT record_comments_revision_check CHECK ((revision > 0)),
    CONSTRAINT record_comments_pkey PRIMARY KEY (id),
    CONSTRAINT record_comments_notification_scope_key UNIQUE (tenant_id, project_id, record_id, id),
    CONSTRAINT record_comments_tenant_id_author_member_id_fkey FOREIGN KEY (tenant_id, author_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (author_member_id),
    CONSTRAINT record_comments_tenant_id_deleted_by_member_id_fkey FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CONSTRAINT record_comments_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_comments_parent_check CHECK (parent_comment_id <> id),
    CONSTRAINT record_comments_parent_fkey FOREIGN KEY (tenant_id, project_id, record_id, parent_comment_id)
        REFERENCES record_comments (tenant_id, project_id, record_id, id) ON DELETE CASCADE
);

CREATE TABLE record_comment_mentions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    comment_id uuid NOT NULL,
    member_id text NOT NULL,
    first_mentioned_revision bigint NOT NULL,
    first_mentioned_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    removed_at timestamp with time zone,
    PRIMARY KEY (tenant_id, project_id, record_id, comment_id, member_id),
    CONSTRAINT record_comment_mentions_revision_check CHECK (first_mentioned_revision > 0),
    CONSTRAINT record_comment_mentions_removal_check CHECK (removed_at >= first_mentioned_at),
    CONSTRAINT record_comment_mentions_scope_comment_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id)
        REFERENCES record_comments(tenant_id, project_id, record_id, id) ON DELETE CASCADE,
    CONSTRAINT record_comment_mentions_tenant_member_fkey FOREIGN KEY (tenant_id, member_id)
        REFERENCES tenant_members(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE member_comment_mention_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind = 'comment_mention'),
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    comment_id uuid NOT NULL,
    event_id text NOT NULL,
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, event_id, recipient_member_id),
    CONSTRAINT member_comment_mention_notifications_header_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind),
    CONSTRAINT member_comment_mention_notifications_mention_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id, recipient_member_id)
        REFERENCES record_comment_mentions(tenant_id, project_id, record_id, comment_id, member_id),
    CONSTRAINT member_comment_mention_notifications_event_fkey FOREIGN KEY (tenant_id, project_id, event_id)
        REFERENCES audit_events(tenant_id, project_id, id)
);

CREATE TABLE member_metric_digest_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind = 'metric_digest'),
    project_id text NOT NULL,
    run_id text NOT NULL,
    run_origin_kind text GENERATED ALWAYS AS ('metric_digest'::text) STORED NOT NULL,
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, run_id, recipient_member_id),
    CONSTRAINT member_metric_digest_notifications_header_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind),
    CONSTRAINT member_metric_digest_notifications_run_fkey FOREIGN KEY (tenant_id, project_id, run_id, run_origin_kind)
        REFERENCES automation_runs(tenant_id, project_id, id, origin_kind)
);

CREATE TABLE member_follower_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    event_id text NOT NULL,
    event_type text NOT NULL,
    comment_id uuid,
    source_node_id text,
    source_node_attempt integer,
    source_flow_key text,
    source_flow_config_revision bigint,
    PRIMARY KEY (tenant_id, project_id, event_id, recipient_member_id),
    UNIQUE (tenant_id, notification_id, event_id),
    CONSTRAINT member_follower_notifications_comment_check CHECK ((event_type = 'work_item.comment_created') = (comment_id IS NOT NULL)),
    CONSTRAINT member_follower_notifications_node_check CHECK (
        num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 0
        OR (num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 4
            AND (source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND source_node_attempt > 0 AND source_flow_config_revision >= 0)),
    CONSTRAINT member_follower_notifications_header_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind),
    CONSTRAINT member_follower_notifications_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT member_follower_notifications_event_fkey FOREIGN KEY (tenant_id, project_id, event_id)
        REFERENCES audit_events(tenant_id, project_id, id),
    CONSTRAINT member_follower_notifications_comment_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id)
        REFERENCES record_comments(tenant_id, project_id, record_id, id),
    CONSTRAINT member_follower_notifications_event_type_check CHECK (event_type IN (
        'work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed',
        'work_item.node_completed', 'work_item.node_returned',
        'work_item.assignees_changed', 'work_item.node_assignees_changed', 'work_item.roles_changed',
        'work_item.comment_created', 'work_item.archived', 'work_item.restored',
        'work_item.terminated', 'work_item.resumed', 'work_item.frozen', 'work_item.unfrozen',
        'work_item.deleted', 'work_item.recovered')),
    CONSTRAINT member_follower_notifications_kind_check CHECK (
        kind = 'followed_work_item' OR (kind = 'comment_reply' AND event_type = 'work_item.comment_created'
            AND comment_id IS NOT NULL AND source_node_id IS NULL)
    )
);

CREATE TABLE account_sessions (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    user_id uuid NOT NULL,
    method text NOT NULL,
    authenticated_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    UNIQUE (digest, user_id),
    CHECK (expires_at > authenticated_at),
    CHECK (revoked_at >= authenticated_at),
    CONSTRAINT account_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id),
    CONSTRAINT account_sessions_method_check CHECK (method IN ('password', 'password_setup', 'code'))
);

CREATE TABLE member_sessions (
    digest bytea NOT NULL,
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    user_id uuid NOT NULL,
    method text NOT NULL,
    authenticated_at timestamptz NOT NULL,
    account_session_digest bytea,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    connection_id uuid,
    CONSTRAINT member_sessions_digest_check CHECK (octet_length(digest) = 32),
    CONSTRAINT member_sessions_time_order CHECK (expires_at > created_at AND authenticated_at <= created_at AND revoked_at >= created_at),
    CONSTRAINT member_sessions_pkey PRIMARY KEY (digest),
    CONSTRAINT member_sessions_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT member_sessions_account_member_fkey FOREIGN KEY (tenant_id, member_id, user_id)
        REFERENCES tenant_members(tenant_id, id, user_id),
    CONSTRAINT member_sessions_account_session_fkey FOREIGN KEY (account_session_digest, user_id)
        REFERENCES account_sessions(digest, user_id),
    CONSTRAINT member_sessions_connection_check CHECK ((method = 'oidc') = (connection_id IS NOT NULL)),
    CONSTRAINT member_sessions_method_check
        CHECK (method IN ('password', 'password_setup', 'oidc', 'code', 'emergency'))
);

CREATE TABLE space_access_requests (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id text NOT NULL,
    applicant_member_id text NOT NULL,
    reason text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    idempotency_key text NOT NULL,
    replaces_request_id text,
    decided_by_member_id text,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    decided_at timestamp with time zone,
    CONSTRAINT space_access_requests_check CHECK ((replaces_request_id <> id)),
    CONSTRAINT space_access_requests_check1 CHECK ((((status = 'pending'::text) AND (decided_by_member_id IS NULL) AND (decided_at IS NULL)) OR ((status = 'superseded'::text) AND (decided_by_member_id IS NULL) AND (decided_at IS NOT NULL)) OR ((status = ANY (ARRAY['approved'::text, 'rejected'::text])) AND (decided_by_member_id IS NOT NULL) AND (decided_at IS NOT NULL)))),
    CONSTRAINT space_access_requests_id_check CHECK (((id COLLATE "C") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT space_access_requests_idempotency_key_check CHECK (((idempotency_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT space_access_requests_reason_check CHECK (((char_length(btrim(reason)) >= 1) AND (char_length(btrim(reason)) <= 500))),
    CONSTRAINT space_access_requests_pkey PRIMARY KEY (tenant_id, space_id, id),
    CONSTRAINT space_access_requests_tenant_id_space_id_applicant_member__key1 UNIQUE (tenant_id, space_id, applicant_member_id, idempotency_key),
    CONSTRAINT space_access_requests_tenant_id_space_id_applicant_member_i_key UNIQUE (tenant_id, space_id, applicant_member_id, id),
    CONSTRAINT space_access_requests_tenant_id_space_id_replaces_request_i_key UNIQUE (tenant_id, space_id, replaces_request_id),
    CONSTRAINT space_access_requests_tenant_id_applicant_member_id_fkey FOREIGN KEY (tenant_id, applicant_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT space_access_requests_tenant_id_decided_by_member_id_fkey FOREIGN KEY (tenant_id, decided_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT space_access_requests_tenant_id_space_id_applicant_member__fkey FOREIGN KEY (tenant_id, space_id, applicant_member_id, replaces_request_id) REFERENCES space_access_requests(tenant_id, space_id, applicant_member_id, id),
    CONSTRAINT space_access_requests_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id)
);

CREATE TABLE space_access_request_recipients (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    request_id text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT space_access_request_recipients_pkey PRIMARY KEY (tenant_id, space_id, request_id, member_id),
    CONSTRAINT space_access_request_recipien_tenant_id_space_id_request_i_fkey FOREIGN KEY (tenant_id, space_id, request_id) REFERENCES space_access_requests(tenant_id, space_id, id),
    CONSTRAINT space_access_request_recipients_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE member_space_access_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    space_id text NOT NULL,
    request_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    review_recipient_member_id text GENERATED ALWAYS AS (
CASE
    WHEN (kind = 'space_access_review'::text) THEN recipient_member_id
    ELSE NULL::text
END) STORED,
    result_applicant_member_id text GENERATED ALWAYS AS (
CASE
    WHEN (kind = 'space_access_result'::text) THEN recipient_member_id
    ELSE NULL::text
END) STORED,
    CONSTRAINT member_space_access_notifications_kind_check CHECK ((kind = ANY (ARRAY['space_access_review'::text, 'space_access_result'::text]))),
    CONSTRAINT member_space_access_notificat_tenant_id_space_id_request_id_key UNIQUE (tenant_id, space_id, request_id, recipient_member_id, kind),
    CONSTRAINT member_space_access_notifications_pkey PRIMARY KEY (tenant_id, notification_id),
    CONSTRAINT member_space_access_notificat_tenant_id_notification_id_re_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind) REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind),
    CONSTRAINT member_space_access_notificat_tenant_id_space_id_request_i_fkey FOREIGN KEY (tenant_id, space_id, request_id, review_recipient_member_id) REFERENCES space_access_request_recipients(tenant_id, space_id, request_id, member_id),
    CONSTRAINT member_space_access_notificat_tenant_id_space_id_result_ap_fkey FOREIGN KEY (tenant_id, space_id, result_applicant_member_id, request_id) REFERENCES space_access_requests(tenant_id, space_id, applicant_member_id, id)
);

CREATE TABLE project_views (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    created_by_member_id text NOT NULL,
    visibility text NOT NULL,
    revision bigint NOT NULL,
    active_generation bigint NOT NULL DEFAULT 1 CHECK (active_generation > 0),
    settings jsonb NOT NULL,
    access_mode text DEFAULT 'project'::text NOT NULL,
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    search_metadata_changed_at timestamptz,
    CONSTRAINT project_view_deleted_actor_requires_time CHECK (((deleted_at IS NOT NULL) OR (deleted_by_member_id IS NULL))),
    CONSTRAINT project_view_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT project_views_access_mode CHECK (((access_mode = ANY (ARRAY['project'::text, 'restricted'::text])) AND ((visibility = 'shared'::text) OR (access_mode = 'project'::text)) AND (NOT (settings ? 'access'::text)))),
    CONSTRAINT project_views_check CHECK (((jsonb_typeof(settings) = 'object'::text) AND (settings ? 'visibility'::text) AND (NOT ((settings ->> 'visibility'::text) IS DISTINCT FROM visibility)))),
    CONSTRAINT project_views_fixed_scope_shape CHECK (
        NOT settings ? 'recordIds' AND settings ? 'scope' AND (
            settings->'scope' = '"condition"'::jsonb OR (
                settings->'scope' = '"fixed"'::jsonb AND jsonb_typeof(settings->'typeId') IS NOT DISTINCT FROM 'string'
                AND length(settings->>'typeId') > 0
            )
        )
    ),
    CONSTRAINT project_views_criteria_audience CHECK (CASE WHEN visibility = 'shared' THEN
        COALESCE(jsonb_typeof(settings->'criteriaAudience') = 'string' AND settings->>'criteriaAudience' IN ('view_readers', 'project_administrators'), false)
        ELSE NOT (settings ? 'criteriaAudience') END),
    CONSTRAINT project_views_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_views_visibility_check CHECK ((visibility = ANY (ARRAY['private'::text, 'shared'::text]))),
    CONSTRAINT project_views_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT project_view_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CONSTRAINT project_views_tenant_id_created_by_member_id_fkey FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT project_views_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE module_defs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    type_id text NOT NULL,
    name text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    hidden boolean DEFAULT false NOT NULL,
    icon text,
    default_view_id text,
    visible_group_ids text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT module_defs_icon_check CHECK ((icon = ANY (ARRAY['layers'::text, 'list'::text, 'board'::text, 'box'::text, 'bookmark'::text, 'clipboard'::text]))),
    CONSTRAINT module_defs_visible_group_ids_check CHECK ((cardinality(visible_group_ids) <= 80)),
    CONSTRAINT module_defs_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT module_defs_default_view_fk FOREIGN KEY (tenant_id, project_id, default_view_id) REFERENCES project_views(tenant_id, project_id, id) ON DELETE RESTRICT,
    CONSTRAINT module_defs_tenant_id_project_id_type_id_fkey FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types(tenant_id, project_id, id)
);

CREATE TABLE metric_boards (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    space_id text NOT NULL,
    project_id text CHECK (project_id <> ''),
    project_scope_key text GENERATED ALWAYS AS (COALESCE(project_id, '')) STORED NOT NULL,
    name text NOT NULL,
    filters jsonb NOT NULL,
    access_mode text NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    search_metadata_changed_at timestamptz,
    created_by_member_id text,
    updated_by_member_id text,
    deleted_at timestamptz,
    deleted_by_member_id text,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, id, project_scope_key),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, space_id, project_id) REFERENCES projects(tenant_id, space_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (created_by_member_id),
    FOREIGN KEY (tenant_id, updated_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (updated_by_member_id),
    FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CONSTRAINT metric_boards_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT metric_boards_access_mode_check CHECK (
        access_mode = 'restricted' OR (project_id IS NULL AND access_mode = 'space') OR (project_id IS NOT NULL AND access_mode = 'project')
    ),
    CHECK (char_length(btrim(name)) BETWEEN 1 AND 120 AND revision > 0),
    CHECK (jsonb_typeof(filters) = 'object'),
    CHECK (updated_at >= created_at AND (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL))
);

CREATE TABLE panorama_views (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id text NOT NULL,
    created_by_member_id text NOT NULL,
    visibility text NOT NULL,
    revision bigint NOT NULL,
    active_generation bigint DEFAULT 1 NOT NULL,
    settings jsonb NOT NULL,
    access_mode text DEFAULT 'space'::text NOT NULL,
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    search_metadata_changed_at timestamptz,
    CONSTRAINT panorama_views_active_generation_check CHECK ((active_generation > 0)),
    CONSTRAINT panorama_view_deleted_actor_requires_time CHECK (((deleted_at IS NOT NULL) OR (deleted_by_member_id IS NULL))),
    CONSTRAINT panorama_view_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT panorama_views_access_mode CHECK (((access_mode = ANY (ARRAY['space'::text, 'restricted'::text])) AND ((visibility = 'shared'::text) OR (access_mode = 'space'::text)) AND (NOT (settings ? 'access'::text)))),
    CONSTRAINT panorama_views_check CHECK (((jsonb_typeof(settings) = 'object'::text) AND (NOT ((settings ->> 'spaceId'::text) IS DISTINCT FROM space_id)) AND (NOT ((settings ->> 'visibility'::text) IS DISTINCT FROM visibility)))),
    CONSTRAINT panorama_views_fixed_scope_shape CHECK (
        NOT settings ? 'records' AND settings ? 'scope' AND settings->'scope' IN ('"condition"'::jsonb, '"fixed"'::jsonb)
    ),
    CONSTRAINT panorama_views_revision_check CHECK ((revision > 0)),
    CONSTRAINT panorama_views_visibility_check CHECK ((visibility = ANY (ARRAY['private'::text, 'shared'::text]))),
    CONSTRAINT panorama_views_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT panorama_view_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CONSTRAINT panorama_views_tenant_id_created_by_member_id_fkey FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT panorama_views_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE metric_charts (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    owner_kind text NOT NULL,
    panorama_view_id text,
    project_id text,
    project_view_id text,
    metric_board_id uuid,
    name text NOT NULL,
    revision bigint NOT NULL,
    query_definition jsonb NOT NULL,
    display jsonb NOT NULL,
    board_settings jsonb,
    update_mode text DEFAULT 'live' NOT NULL CHECK (update_mode IN ('live','snapshot')),
    deleted_at timestamp with time zone,
    deleted_by_member_id text,
    created_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    updated_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    search_metadata_changed_at timestamptz,
    CONSTRAINT metric_charts_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT metric_charts_owner_check CHECK (
        (owner_kind = 'panorama_view' AND panorama_view_id IS NOT NULL AND project_id IS NULL AND project_view_id IS NULL AND metric_board_id IS NULL)
        OR (owner_kind = 'project_view' AND panorama_view_id IS NULL AND project_id IS NOT NULL AND project_view_id IS NOT NULL AND metric_board_id IS NULL)
        OR (owner_kind = 'metric_board' AND panorama_view_id IS NULL AND project_id IS NULL AND project_view_id IS NULL AND metric_board_id IS NOT NULL)
    ),
    CONSTRAINT metric_charts_board_settings_check CHECK (
        (owner_kind = 'metric_board') = (board_settings IS NOT NULL)
        AND (board_settings IS NULL OR (jsonb_typeof(board_settings) = 'object'
            AND jsonb_typeof(board_settings->'source') IS NOT DISTINCT FROM 'object'
            AND (NOT (board_settings ? 'layout') OR jsonb_typeof(board_settings->'layout') = 'object')))
    ),
    CONSTRAINT metric_charts_deleted_actor_requires_time CHECK (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL),
    CONSTRAINT metric_charts_timestamp_order CHECK (updated_at >= created_at),
    CONSTRAINT metric_charts_query_check CHECK (jsonb_typeof(query_definition) = 'object'),
    CONSTRAINT metric_charts_display_check CHECK (jsonb_typeof(display) = 'object'),
    CONSTRAINT metric_charts_name_check CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    CONSTRAINT metric_charts_revision_check CHECK (revision > 0),
    CONSTRAINT metric_charts_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT metric_charts_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    CONSTRAINT metric_charts_panorama_view_fk FOREIGN KEY (tenant_id, panorama_view_id) REFERENCES panorama_views(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT metric_charts_project_view_fk FOREIGN KEY (tenant_id, project_id, project_view_id)
        REFERENCES project_views(tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT metric_charts_board_fk FOREIGN KEY (tenant_id, metric_board_id)
        REFERENCES metric_boards(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT metric_charts_id_owner_kind_key UNIQUE (tenant_id, id, owner_kind)
);

CREATE TABLE tenant_permission_groups (
    tenant_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    active boolean DEFAULT true NOT NULL,
    space_id text,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    CONSTRAINT tenant_permission_groups_name_check CHECK (((char_length(btrim(name)) >= 1) AND (char_length(btrim(name)) <= 120))),
    CONSTRAINT tenant_permission_groups_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_permission_groups_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT tenant_permission_groups_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT permission_group_space_fk FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT tenant_permission_groups_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE panorama_view_group_grants (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    group_id text NOT NULL,
    role text NOT NULL,
    CONSTRAINT panorama_view_group_grants_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'collaborator'::text]))),
    CONSTRAINT panorama_view_group_grants_pkey PRIMARY KEY (tenant_id, view_id, group_id),
    CONSTRAINT panorama_view_group_grants_tenant_id_group_id_fkey FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT panorama_view_group_grants_tenant_id_view_id_fkey FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE panorama_view_member_grants (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL,
    CONSTRAINT panorama_view_member_grants_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'collaborator'::text]))),
    CONSTRAINT panorama_view_member_grants_pkey PRIMARY KEY (tenant_id, view_id, member_id),
    CONSTRAINT panorama_view_member_grants_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT panorama_view_member_grants_tenant_id_view_id_fkey FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE panorama_view_records (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    CONSTRAINT panorama_view_records_pkey PRIMARY KEY (tenant_id, view_id, project_id, record_id),
    CONSTRAINT panorama_view_records_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT panorama_view_records_tenant_id_view_id_fkey FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE panorama_workload_view_pins (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    view_id text NOT NULL,
    pinned_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT panorama_workload_view_pins_pkey PRIMARY KEY (tenant_id, member_id, view_id),
    CONSTRAINT panorama_workload_view_pins_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT panorama_workload_view_pins_tenant_id_view_id_fkey FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_creation_idempotency (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    key text NOT NULL,
    request_hash bytea NOT NULL,
    project_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_creation_idempotency_key_check CHECK ((key ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT project_creation_idempotency_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT project_creation_idempotency_pkey PRIMARY KEY (tenant_id, member_id, key),
    CONSTRAINT project_creation_idempotency_tenant_id_project_id_key UNIQUE (tenant_id, project_id),
    CONSTRAINT project_creation_idempotency_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT project_creation_idempotency_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE project_cross_project_date_rule_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL,
    bindings jsonb NOT NULL,
    CONSTRAINT project_cross_project_date_rule_bindings_bindings_check CHECK (((jsonb_typeof(bindings) = 'array'::text) AND (jsonb_array_length(bindings) <= 128))),
    CONSTRAINT project_cross_project_date_rule_bindings_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_cross_project_date_rule_bindings_pkey PRIMARY KEY (tenant_id, project_id),
    CONSTRAINT project_cross_project_date_rule_bindi_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_cross_space_field_binding_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT project_cross_space_field_binding_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_cross_space_field_binding_revisions_pkey PRIMARY KEY (tenant_id, project_id),
    CONSTRAINT project_cross_space_field_binding_rev_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_cross_space_field_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    field_id text NOT NULL,
    relation_id text NOT NULL,
    candidate_scope jsonb NOT NULL,
    peer_config_revision bigint NOT NULL,
    CONSTRAINT project_cross_space_field_bindings_candidate_scope_check CHECK ((jsonb_typeof(candidate_scope) = 'object'::text)),
    CONSTRAINT project_cross_space_field_bindings_field_id_check CHECK ((field_id ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT project_cross_space_field_bindings_peer_config_revision_check CHECK ((peer_config_revision > 0)),
    CONSTRAINT project_cross_space_field_bindings_type_id_check CHECK ((type_id ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT project_cross_space_field_bin_tenant_id_project_id_type_id__key UNIQUE (tenant_id, project_id, type_id, relation_id),
    CONSTRAINT project_cross_space_field_bindings_pkey PRIMARY KEY (tenant_id, project_id, type_id, field_id),
    CONSTRAINT project_cross_space_field_bindings_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES project_cross_space_field_binding_revisions(tenant_id, project_id) ON DELETE CASCADE,
    CONSTRAINT project_cross_space_field_bindings_tenant_id_relation_id_fkey FOREIGN KEY (tenant_id, relation_id) REFERENCES cross_space_relations(tenant_id, id)
);

CREATE TABLE project_definition_drafts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL,
    base_project_revision bigint NOT NULL,
    snapshot jsonb NOT NULL,
    restored_from_revision bigint,
    CONSTRAINT project_definition_draft_restore_order CHECK ((restored_from_revision <= base_project_revision)),
    CONSTRAINT project_definition_drafts_base_project_revision_check CHECK ((base_project_revision > 0)),
    CONSTRAINT project_definition_drafts_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_definition_drafts_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT project_definition_drafts_pkey PRIMARY KEY (tenant_id, project_id),
    CONSTRAINT project_definition_drafts_identity UNIQUE (tenant_id, project_id, revision),
    CONSTRAINT project_definition_draft_restore_source_fk FOREIGN KEY (tenant_id, project_id, restored_from_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT project_definition_drafts_tenant_id_project_id_base_projec_fkey FOREIGN KEY (tenant_id, project_id, base_project_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision)
);

CREATE TABLE project_members (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    node_intent_grant_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    CONSTRAINT project_members_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'editor'::text, 'viewer'::text]))),
    CONSTRAINT project_members_pkey PRIMARY KEY (tenant_id, project_id, member_id),
    CONSTRAINT project_members_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT project_members_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE project_role_default_binding_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT project_role_default_binding_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_role_default_binding_revisions_pkey PRIMARY KEY (tenant_id, project_id),
    CONSTRAINT project_role_default_binding_revision_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_role_default_binding_members (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    binding_key text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT project_role_default_binding_members_binding_key_check CHECK ((binding_key ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT project_role_default_binding_members_pkey PRIMARY KEY (tenant_id, project_id, binding_key, member_id),
    CONSTRAINT project_role_default_binding__tenant_id_project_id_member__fkey FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id) ON DELETE CASCADE,
    CONSTRAINT project_role_default_binding_members_tenant_id_project_id_fkey FOREIGN KEY (tenant_id, project_id) REFERENCES project_role_default_binding_revisions(tenant_id, project_id) ON DELETE CASCADE
);

CREATE TABLE project_template_drafts (
    tenant_id text NOT NULL,
    template_id text NOT NULL,
    draft_revision bigint NOT NULL,
    source_project_id text,
    name text NOT NULL,
    description text NOT NULL,
    space_id text NOT NULL,
    snapshot jsonb NOT NULL,
    source_project_config_revision bigint,
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    CONSTRAINT project_template_draft_definition_check CHECK (jsonb_typeof(snapshot -> 'definition') IS NOT DISTINCT FROM 'object'),
    CONSTRAINT project_template_draft_source_config_requires_project CHECK (((source_project_config_revision IS NULL) OR (source_project_id IS NOT NULL))),
    CONSTRAINT project_template_drafts_description_check CHECK ((length(description) <= 500)),
    CONSTRAINT project_template_drafts_draft_revision_check CHECK ((draft_revision > 0)),
    CONSTRAINT project_template_drafts_name_check CHECK (((length(btrim(name)) >= 1) AND (length(btrim(name)) <= 120))),
    CONSTRAINT project_template_drafts_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT project_template_drafts_pkey PRIMARY KEY (tenant_id, template_id),
    CONSTRAINT project_template_draft_source_config_fk FOREIGN KEY (tenant_id, source_project_id, source_project_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT project_template_drafts_tenant_id_source_project_id_fkey FOREIGN KEY (tenant_id, source_project_id) REFERENCES projects(tenant_id, id),
    CONSTRAINT project_template_drafts_tenant_id_space_id_source_project__fkey FOREIGN KEY (tenant_id, space_id, source_project_id) REFERENCES projects(tenant_id, space_id, id),
    CONSTRAINT project_template_drafts_tenant_id_template_id_scope_space__fkey FOREIGN KEY (tenant_id, template_id, space_id) REFERENCES project_templates(tenant_id, id, space_id)
);

CREATE TABLE project_template_lifecycle_audit (
    tenant_id text NOT NULL,
    template_id text NOT NULL,
    revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    action text NOT NULL,
    occurred_at timestamp with time zone NOT NULL,
    CONSTRAINT project_template_lifecycle_audit_action_check CHECK ((action = ANY (ARRAY['deleted'::text, 'restored'::text]))),
    CONSTRAINT project_template_lifecycle_audit_revision_check CHECK ((revision > 1)),
    CONSTRAINT project_template_lifecycle_audit_pkey PRIMARY KEY (tenant_id, template_id, revision),
    CONSTRAINT project_template_lifecycle_audit_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT project_template_lifecycle_audit_tenant_id_template_id_fkey FOREIGN KEY (tenant_id, template_id) REFERENCES project_templates(tenant_id, id)
);

CREATE TABLE project_template_revisions (
    tenant_id text NOT NULL,
    template_id text NOT NULL,
    revision bigint NOT NULL,
    draft_revision bigint,
    name text NOT NULL,
    description text NOT NULL,
    space_id text NOT NULL,
    snapshot jsonb NOT NULL,
    published_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    auto_upgrade_unfinished boolean NOT NULL DEFAULT false,
    source_project_id text,
    source_project_config_revision bigint,
    CONSTRAINT project_template_release_definition_check CHECK (jsonb_typeof(snapshot -> 'definition') IS NOT DISTINCT FROM 'object'),
    CONSTRAINT project_template_release_source_config_pair CHECK (((source_project_id IS NULL) = (source_project_config_revision IS NULL))),
    CONSTRAINT project_template_revisions_description_check CHECK ((length(description) <= 500)),
    CONSTRAINT project_template_revisions_draft_revision_check CHECK ((draft_revision > 0)),
    CONSTRAINT project_template_revisions_name_check CHECK (((length(btrim(name)) >= 1) AND (length(btrim(name)) <= 120))),
    CONSTRAINT project_template_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT project_template_revisions_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT project_template_release_scoped_unique UNIQUE (tenant_id, space_id, template_id, revision),
    CONSTRAINT project_template_revisions_pkey PRIMARY KEY (tenant_id, template_id, revision),
    CONSTRAINT project_template_revisions_tenant_id_template_id_draft_revi_key UNIQUE (tenant_id, template_id, draft_revision),
    CONSTRAINT project_template_release_source_config_fk FOREIGN KEY (tenant_id, source_project_id, source_project_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT project_template_release_source_project_space_fk FOREIGN KEY (tenant_id, space_id, source_project_id) REFERENCES projects(tenant_id, space_id, id),
    CONSTRAINT project_template_revisions_tenant_id_template_id_scope_spa_fkey FOREIGN KEY (tenant_id, template_id, space_id) REFERENCES project_templates(tenant_id, id, space_id)
);

CREATE TABLE project_view_group_grants (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_id text NOT NULL,
    group_id text NOT NULL,
    role text NOT NULL,
    CONSTRAINT project_view_group_grants_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'collaborator'::text]))),
    CONSTRAINT project_view_group_grants_pkey PRIMARY KEY (tenant_id, project_id, view_id, group_id),
    CONSTRAINT project_view_group_grants_tenant_id_group_id_fkey FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT project_view_group_grants_tenant_id_project_id_view_id_fkey FOREIGN KEY (tenant_id, project_id, view_id) REFERENCES project_views(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE project_view_member_grants (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL,
    CONSTRAINT project_view_member_grants_role_check CHECK ((role = ANY (ARRAY['viewer'::text, 'collaborator'::text]))),
    CONSTRAINT project_view_member_grants_pkey PRIMARY KEY (tenant_id, project_id, view_id, member_id),
    CONSTRAINT project_view_member_grants_tenant_id_project_id_member_id_fkey FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id) ON DELETE CASCADE,
    CONSTRAINT project_view_member_grants_tenant_id_project_id_view_id_fkey FOREIGN KEY (tenant_id, project_id, view_id) REFERENCES project_views(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE project_view_records (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_id text NOT NULL,
    record_id uuid NOT NULL,
    binding_stamp uuid DEFAULT gen_random_uuid() NOT NULL,
    CONSTRAINT project_view_records_pkey PRIMARY KEY (tenant_id, project_id, view_id, record_id),
    CONSTRAINT project_view_records_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT project_view_records_tenant_id_project_id_view_id_fkey FOREIGN KEY (tenant_id, project_id, view_id) REFERENCES project_views(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE record_assignees (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT task_assignees_pkey PRIMARY KEY (tenant_id, project_id, record_id, member_id),
    CONSTRAINT record_assignees_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT task_assignees_tenant_id_project_id_member_id_fkey FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id)
);

CREATE TABLE record_followers (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    member_id text NOT NULL,
    created_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    PRIMARY KEY (tenant_id, project_id, record_id, member_id),
    CONSTRAINT record_followers_record_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_followers_project_member_fkey FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id) ON DELETE CASCADE
);

CREATE TABLE relation_defs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    reverse_name text NOT NULL,
    source_type_id text NOT NULL,
    target_type_id text NOT NULL,
    target_field_id text,
    target_option_id text,
    source_max integer,
    target_max integer,
    hierarchy boolean NOT NULL DEFAULT false,
    CONSTRAINT relation_defs_check CHECK (((target_field_id IS NULL) = (target_option_id IS NULL))),
    CONSTRAINT relation_defs_source_max_check CHECK ((source_max > 0)),
    CONSTRAINT relation_defs_target_max_check CHECK ((target_max > 0)),
    CONSTRAINT relation_defs_hierarchy_shape CHECK (NOT hierarchy OR
        (target_max IS NOT DISTINCT FROM 1 AND source_max IS NULL AND target_field_id IS NULL AND target_option_id IS NULL)),
    CONSTRAINT relation_defs_pkey PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT relation_defs_link_projection_key UNIQUE (tenant_id, project_id, id, source_type_id, target_type_id, hierarchy),
    CONSTRAINT relation_defs_tenant_id_project_id_source_type_id_fkey FOREIGN KEY (tenant_id, project_id, source_type_id) REFERENCES entity_types(tenant_id, project_id, id),
    CONSTRAINT relation_defs_tenant_id_project_id_target_type_id_fkey FOREIGN KEY (tenant_id, project_id, target_type_id) REFERENCES entity_types(tenant_id, project_id, id),
    CONSTRAINT relation_defs_tenant_id_project_id_target_type_id_target_f_fkey FOREIGN KEY (tenant_id, project_id, target_type_id, target_field_id, target_option_id) REFERENCES field_options(tenant_id, project_id, type_id, field_id, id)
);

CREATE TABLE record_links (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    relation_id text NOT NULL,
    source_type_id text NOT NULL,
    target_type_id text NOT NULL,
    source_id uuid NOT NULL,
    target_id uuid NOT NULL,
    hierarchy boolean NOT NULL DEFAULT false,
    CONSTRAINT record_links_check CHECK ((source_id <> target_id)),
    CONSTRAINT record_links_pkey PRIMARY KEY (tenant_id, project_id, relation_id, source_id, target_id),
    CONSTRAINT record_links_relation_projection_fkey
        FOREIGN KEY (tenant_id, project_id, relation_id, source_type_id, target_type_id, hierarchy)
        REFERENCES relation_defs(tenant_id, project_id, id, source_type_id, target_type_id, hierarchy) ON UPDATE CASCADE,
    CONSTRAINT record_links_tenant_id_project_id_source_type_id_source_id_fkey FOREIGN KEY (tenant_id, project_id, source_type_id, source_id) REFERENCES records(tenant_id, project_id, type_id, id),
    CONSTRAINT record_links_tenant_id_project_id_target_type_id_target_id_fkey FOREIGN KEY (tenant_id, project_id, target_type_id, target_id) REFERENCES records(tenant_id, project_id, type_id, id)
);

CREATE TABLE notification_channels (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id uuid NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    endpoint_host text NOT NULL,
    endpoint_ciphertext bytea NOT NULL,
    webhook_signing_seed bytea,
    feishu_secret_ciphertext bytea,
    enabled boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    created_by_member_id text NOT NULL,
    updated_by_member_id text NOT NULL,
    created_at timestamptz DEFAULT statement_timestamp() NOT NULL,
    updated_at timestamptz DEFAULT statement_timestamp() NOT NULL,
    deleted_by_member_id text,
    deleted_at timestamptz,
    PRIMARY KEY (tenant_id, space_id, id),
    UNIQUE (tenant_id, space_id, id, kind),
    CONSTRAINT notification_channels_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT notification_channels_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT notification_channels_endpoint_check CHECK (
        char_length(endpoint_host) BETWEEN 1 AND 253 AND octet_length(endpoint_ciphertext) BETWEEN 29 AND 2076),
    CONSTRAINT notification_channels_signing_check CHECK (
        (kind = 'webhook' AND webhook_signing_seed IS NOT NULL AND octet_length(webhook_signing_seed) = 32
            AND feishu_secret_ciphertext IS NULL)
        OR (kind = 'feishu_bot' AND webhook_signing_seed IS NULL
            AND (feishu_secret_ciphertext IS NULL OR octet_length(feishu_secret_ciphertext) BETWEEN 29 AND 540))),
    CONSTRAINT notification_channels_revision_check CHECK (generation >= 1 AND revision >= generation AND updated_at >= created_at),
    CONSTRAINT notification_channels_tombstone_check CHECK (
        (deleted_at IS NULL AND deleted_by_member_id IS NULL)
        OR (deleted_at IS NOT NULL AND deleted_by_member_id IS NOT NULL AND NOT enabled AND deleted_at >= created_at)),
    CONSTRAINT notification_channels_space_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT notification_channels_creator_fkey FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT notification_channels_updater_fkey FOREIGN KEY (tenant_id, updated_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT notification_channels_deleter_fkey FOREIGN KEY (tenant_id, deleted_by_member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE notification_channel_deliveries (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    record_id uuid,
    origin_kind text GENERATED ALWAYS AS (CASE WHEN record_id IS NULL THEN 'metric_digest' ELSE 'work_item' END) STORED NOT NULL,
    space_id text NOT NULL,
    channel_id uuid NOT NULL,
    channel_kind text NOT NULL,
    channel_generation bigint NOT NULL,
    id uuid NOT NULL,
    notification_template jsonb,
    status text DEFAULT 'pending' NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamptz DEFAULT statement_timestamp(),
    last_due_at timestamptz,
    lease_token uuid,
    lease_expires_at timestamptz,
    last_attempt_at timestamptz,
    deadline_at timestamptz,
    last_status_code integer,
    failure_reason text,
    created_at timestamptz DEFAULT statement_timestamp() NOT NULL,
    finished_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, project_id, run_id),
    CONSTRAINT notification_channel_deliveries_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT notification_channel_deliveries_template_check CHECK (
        (origin_kind = 'work_item' AND jsonb_typeof(notification_template) IS NOT DISTINCT FROM 'object')
        OR (origin_kind = 'metric_digest' AND notification_template IS NULL)),
    CONSTRAINT notification_channel_deliveries_status_check CHECK (
        status IN ('pending', 'leased', 'retrying', 'delivered', 'failed', 'canceled')
        AND ((status IN ('pending', 'retrying')) = (next_attempt_at IS NOT NULL))
        AND ((status = 'leased') = (lease_token IS NOT NULL))
        AND ((status = 'leased') = (lease_expires_at IS NOT NULL))
        AND ((status IN ('delivered', 'failed', 'canceled')) = (finished_at IS NOT NULL))),
    CONSTRAINT notification_channel_deliveries_attempt_check CHECK (
        channel_generation > 0 AND attempt_count BETWEEN 0 AND 10
        AND ((attempt_count = 0) = (last_attempt_at IS NULL))
        AND ((attempt_count = 0) = (deadline_at IS NULL))
        AND (last_status_code IS NULL OR last_status_code BETWEEN 100 AND 599)),
    CONSTRAINT notification_channel_deliveries_reason_check CHECK (failure_reason ~ '^[a-z][a-z0-9_]{0,79}$'),
    CONSTRAINT notification_channel_deliveries_channel_fkey FOREIGN KEY (tenant_id, space_id, channel_id, channel_kind)
        REFERENCES notification_channels(tenant_id, space_id, id, kind),
    CONSTRAINT notification_channel_deliveries_run_fkey FOREIGN KEY (tenant_id, project_id, run_id, record_id)
        REFERENCES automation_runs(tenant_id, project_id, id, source_record_id),
    CONSTRAINT notification_channel_deliveries_run_origin_fkey FOREIGN KEY (tenant_id, project_id, run_id, origin_kind)
        REFERENCES automation_runs(tenant_id, project_id, id, origin_kind)
);

CREATE TABLE record_node_assignees (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    type_id text NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    node_id text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT record_node_assignees_node_id_check CHECK (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT record_node_assignees_pkey PRIMARY KEY (tenant_id, project_id, record_id, flow_config_revision, flow_key, node_id, member_id),
    CONSTRAINT record_node_assignees_tenant_id_project_id_flow_config_rev_fkey FOREIGN KEY (tenant_id, project_id, flow_config_revision, type_id, flow_key) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT record_node_assignees_tenant_id_project_id_member_id_fkey FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id) ON DELETE NO ACTION,
    CONSTRAINT record_node_assignees_tenant_id_project_id_record_id_recor_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_node_attempts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    node_id text NOT NULL,
    attempt integer NOT NULL,
    "position" bigint GENERATED ALWAYS AS IDENTITY (
        SEQUENCE NAME record_node_attempts_position_seq
        START WITH 1
        INCREMENT BY 1
        NO MINVALUE
        NO MAXVALUE
        CACHE 1
    ),
    snapshot jsonb NOT NULL,
    action_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    opinion_stamps jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(opinion_stamps)='object'),
    current_node_id text GENERATED ALWAYS AS (
CASE
    WHEN ((snapshot ->> 'invalidatedAt'::text) IS NULL) THEN node_id
    ELSE NULL::text
END) STORED,
    dwell_opened_at timestamp with time zone,
    CONSTRAINT record_node_attempts_attempt_check CHECK ((attempt > 0)),
    CONSTRAINT record_node_attempts_check CHECK (((jsonb_typeof(snapshot) = 'object'::text) AND (NOT ((snapshot -> 'nodeId'::text) IS DISTINCT FROM to_jsonb(node_id))) AND (NOT ((snapshot -> 'attempt'::text) IS DISTINCT FROM to_jsonb(attempt))))),
    CONSTRAINT record_node_attempts_current_unique UNIQUE (tenant_id, project_id, record_id, current_node_id) DEFERRABLE INITIALLY DEFERRED,
    CONSTRAINT record_node_attempts_pkey PRIMARY KEY (tenant_id, project_id, record_id, node_id, attempt),
    CONSTRAINT record_node_attempts_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_node_personal_plan_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    type_id text NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    workflow_epoch bigint NOT NULL,
    node_id text NOT NULL,
    revision bigint NOT NULL,
    record_revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    mode text NOT NULL,
    change_kind text NOT NULL,
    start_date date,
    due_date date,
    estimate_minutes integer,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT record_node_personal_plan_revisions_change_kind_check CHECK ((change_kind = ANY (ARRAY['mode'::text, 'schedule'::text]))),
    CONSTRAINT record_node_personal_plan_revisions_check CHECK (((workflow_epoch = 0) OR (workflow_epoch <= record_revision))),
    CONSTRAINT record_node_personal_plan_revisions_check1 CHECK (((start_date IS NULL) OR (due_date IS NULL) OR (start_date <= due_date))),
    CONSTRAINT record_node_personal_plan_revisions_check2 CHECK (((change_kind <> 'mode'::text) OR ((start_date IS NULL) AND (due_date IS NULL) AND (estimate_minutes IS NULL)))),
    CONSTRAINT record_node_personal_plan_revisions_check3 CHECK (((change_kind <> 'schedule'::text) OR (mode = 'per_person'::text))),
    CONSTRAINT record_node_personal_plan_revisions_due_date_check CHECK (((due_date >= '0001-01-01'::date) AND (due_date <= '9999-12-31'::date))),
    CONSTRAINT record_node_personal_plan_revisions_estimate_minutes_check CHECK (((estimate_minutes >= 0) AND (estimate_minutes <= 525600))),
    CONSTRAINT record_node_personal_plan_revisions_mode_check CHECK ((mode = ANY (ARRAY['node_total'::text, 'per_person'::text, 'dynamic'::text]))),
    CONSTRAINT record_node_personal_plan_revisions_node_id_check CHECK (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT record_node_personal_plan_revisions_record_revision_check CHECK ((record_revision > 0)),
    CONSTRAINT record_node_personal_plan_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT record_node_personal_plan_revisions_start_date_check CHECK (((start_date >= '0001-01-01'::date) AND (start_date <= '9999-12-31'::date))),
    CONSTRAINT record_node_personal_plan_revisions_workflow_epoch_check CHECK ((workflow_epoch >= 0)),
    CONSTRAINT record_node_personal_plan_revisions_pkey PRIMARY KEY (tenant_id, project_id, record_id, flow_config_revision, flow_key, workflow_epoch, node_id, revision),
    CONSTRAINT record_node_personal_plan_rev_tenant_id_project_id_flow_co_fkey FOREIGN KEY (tenant_id, project_id, flow_config_revision, type_id, flow_key) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT record_node_personal_plan_rev_tenant_id_project_id_record__fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_node_personal_plan_revisi_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE record_node_task_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    task_id uuid NOT NULL,
    owner_id uuid NOT NULL,
    owner_type_id text NOT NULL,
    owner_flow_revision bigint NOT NULL,
    owner_flow_key text NOT NULL,
    owner_workflow_epoch bigint NOT NULL,
    owner_node_id text NOT NULL,
    CONSTRAINT record_node_task_bindings_owner_node_id_check CHECK (((owner_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT record_node_task_bindings_owner_workflow_epoch_check CHECK ((owner_workflow_epoch >= 0)),
    CONSTRAINT record_node_task_bindings_pkey PRIMARY KEY (tenant_id, project_id, task_id),
    CONSTRAINT record_node_task_bindings_tenant_id_project_id_owner_flow__fkey FOREIGN KEY (tenant_id, project_id, owner_flow_revision, owner_type_id, owner_flow_key) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT record_node_task_bindings_tenant_id_project_id_owner_id_ow_fkey FOREIGN KEY (tenant_id, project_id, owner_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_node_task_bindings_tenant_id_project_id_task_id_own_fkey FOREIGN KEY (tenant_id, project_id, task_id, owner_id) REFERENCES tasks(tenant_id, project_id, id, owner_id),
    CONSTRAINT record_node_task_bindings_tenant_id_project_id_task_id_tas_fkey FOREIGN KEY (tenant_id, project_id, task_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_node_review_stamps (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    node_id text NOT NULL,
    attempt integer NOT NULL,
    member_id text NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('review_trim','review_add','review_issue')),
    stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    PRIMARY KEY (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose),
    CONSTRAINT record_node_review_stamps_attempt_fkey FOREIGN KEY (tenant_id,project_id,record_id,node_id,attempt)
        REFERENCES record_node_attempts (tenant_id,project_id,record_id,node_id,attempt) ON DELETE CASCADE
);

CREATE TABLE record_plan_activity_dependencies (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    root_record_id uuid NOT NULL,
    target_record_id uuid NOT NULL,
    target_node_id text DEFAULT ''::text NOT NULL,
    predecessor_record_id uuid NOT NULL,
    predecessor_node_id text DEFAULT ''::text NOT NULL,
    kind text NOT NULL,
    schedule_linked boolean DEFAULT true NOT NULL,
    mutation_stamp uuid DEFAULT gen_random_uuid() NOT NULL,
    predecessor_task_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (predecessor_node_id = ''::text) THEN predecessor_record_id
    ELSE NULL::uuid
END) STORED,
    target_task_id uuid GENERATED ALWAYS AS (
CASE
    WHEN (target_node_id = ''::text) THEN target_record_id
    ELSE NULL::uuid
END) STORED,
    CONSTRAINT record_plan_activity_dependencies_check CHECK (((target_node_id <> ''::text) OR (predecessor_node_id <> ''::text))),
    CONSTRAINT record_plan_activity_dependencies_check1 CHECK (((target_node_id = ''::text) OR (target_record_id = root_record_id))),
    CONSTRAINT record_plan_activity_dependencies_check2 CHECK (((predecessor_node_id = ''::text) OR (predecessor_record_id = root_record_id))),
    CONSTRAINT record_plan_activity_dependencies_check3 CHECK (((target_record_id <> predecessor_record_id) OR (target_node_id <> predecessor_node_id))),
    CONSTRAINT record_plan_activity_dependencies_kind_check CHECK (((kind = 'finish_to_finish'::text) OR ((kind = 'finish_to_start'::text) AND ((target_node_id <> ''::text) OR (target_record_id <> predecessor_record_id))))),
    CONSTRAINT record_plan_activity_dependencies_pkey PRIMARY KEY (tenant_id, project_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id),
    CONSTRAINT record_plan_activity_depende_tenant_id_project_id_predece_fkey1 FOREIGN KEY (tenant_id, project_id, predecessor_task_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT record_plan_activity_depende_tenant_id_project_id_target__fkey1 FOREIGN KEY (tenant_id, project_id, target_task_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT record_plan_activity_dependen_tenant_id_project_id_predece_fkey FOREIGN KEY (tenant_id, project_id, predecessor_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_plan_activity_dependen_tenant_id_project_id_root_re_fkey FOREIGN KEY (tenant_id, project_id, root_record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_plan_activity_dependen_tenant_id_project_id_target__fkey FOREIGN KEY (tenant_id, project_id, target_record_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_plan_activity_durations (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    workflow_epoch bigint NOT NULL,
    workdays integer NOT NULL,
    CONSTRAINT record_plan_activity_durations_check CHECK (
CASE
    WHEN (node_id = ''::text) THEN ((flow_config_revision = 0) AND (flow_key = ''::text) AND (workflow_epoch = 0))
    ELSE ((flow_config_revision > 0) AND (flow_key <> ''::text))
END),
    CONSTRAINT record_plan_activity_durations_node_id_check CHECK (((node_id = ''::text) OR ((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text))),
    CONSTRAINT record_plan_activity_durations_workdays_check CHECK (((workdays >= 1) AND (workdays <= 366))),
    CONSTRAINT record_plan_activity_durations_workflow_epoch_check CHECK ((workflow_epoch >= 0)),
    CONSTRAINT record_plan_activity_durations_pkey PRIMARY KEY (tenant_id, project_id, record_id, node_id, flow_config_revision, flow_key, workflow_epoch),
    CONSTRAINT record_plan_activity_duration_tenant_id_project_id_record__fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE record_plan_drafts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT record_plan_drafts_revision_check CHECK ((revision > 0)),
    CONSTRAINT record_plan_drafts_pkey PRIMARY KEY (tenant_id, project_id, record_id),
    CONSTRAINT record_plan_drafts_tenant_id_project_id_record_id_record_s_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE record_plan_draft_cells (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    row_id text COLLATE "C" NOT NULL,
    cell jsonb NOT NULL,
    pin jsonb GENERATED ALWAYS AS (COALESCE(cell->'pin','null'::jsonb)) STORED NOT NULL,
    CONSTRAINT record_plan_draft_cells_row_id_check CHECK (
        row_id ~ '^record:[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
        OR row_id ~ '^node:[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}:[A-Za-z0-9_.-]{1,128}$'),
    CONSTRAINT record_plan_draft_cells_cell_check CHECK (
        jsonb_typeof(cell) = 'object'
        AND jsonb_typeof(cell->'base') IS NOT DISTINCT FROM 'object'
        AND (cell #>> '{edit,rowId}') IS NOT DISTINCT FROM row_id),
    CONSTRAINT record_plan_draft_cells_pin_check CHECK (
        CASE
            WHEN row_id LIKE 'record:%' THEN pin = 'null'::jsonb
            WHEN jsonb_typeof(pin) = 'object' THEN
                pin ?& ARRAY['id','revision','epoch']
                AND (pin - ARRAY['id','revision','epoch']) = '{}'::jsonb
                AND jsonb_typeof(pin->'id') = 'string' AND (pin->>'id') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
                AND jsonb_typeof(pin->'revision') = 'number' AND (pin->>'revision') ~ '^[1-9][0-9]{0,18}$'
                AND (pin->'revision') <= '9223372036854775807'::jsonb
                AND jsonb_typeof(pin->'epoch') = 'number' AND (pin->>'epoch') ~ '^(0|[1-9][0-9]{0,18})$'
                AND (pin->'epoch') <= '9223372036854775807'::jsonb
            ELSE false
        END),
    CONSTRAINT record_plan_draft_cells_pkey PRIMARY KEY (tenant_id, project_id, record_id, row_id, pin),
    CONSTRAINT record_plan_draft_cells_draft_fkey FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES record_plan_drafts(tenant_id, project_id, record_id) ON DELETE CASCADE
);

CREATE TABLE record_plan_generated_deliverables (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    source_id uuid NOT NULL,
    source_node_id text NOT NULL,
    source_workflow_id text NOT NULL,
    source_workflow_epoch bigint DEFAULT 0 NOT NULL,
    binding_id text NOT NULL,
    source_config_revision bigint NOT NULL,
    deliverable_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    requires_completion boolean DEFAULT false NOT NULL,
    conclusion_node_id text DEFAULT ''::text NOT NULL,
    conclusion_workflow_id text DEFAULT ''::text NOT NULL,
    conclusion_flow_config_revision bigint DEFAULT 0 NOT NULL,
    conclusion_workflow_epoch bigint DEFAULT 0 NOT NULL,
    element_key text DEFAULT ''::text NOT NULL,
    trimmable boolean DEFAULT false NOT NULL,
    require_conclusion text DEFAULT ''::text NOT NULL,
    binding_state text DEFAULT 'attached'::text NOT NULL,
    trimmed_node_attempt integer,
    CONSTRAINT record_plan_generated_deliverables_element_check CHECK (
        (element_key = '' AND NOT trimmable) OR
        ((element_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$' AND source_node_id <> '')
    ),
    CONSTRAINT record_plan_generated_deliverables_requirement_check CHECK (
        require_conclusion = '' OR (require_conclusion IN ('not_failed', 'passed') AND requires_completion AND conclusion_node_id <> '')
    ),
    CONSTRAINT record_plan_generated_deliverables_trim_check CHECK (
        (binding_state = 'attached' AND trimmed_node_attempt IS NULL) OR
        (binding_state IN ('trimmed','detached') AND trimmable AND trimmed_node_attempt IS NOT NULL AND trimmed_node_attempt > 0)
    ),
    CONSTRAINT record_plan_generated_deliverables_conclusion_pin_check CHECK ((((conclusion_node_id = ''::text) AND (conclusion_workflow_id = ''::text) AND (conclusion_flow_config_revision = 0) AND (conclusion_workflow_epoch = 0)) OR (((conclusion_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND ((conclusion_workflow_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (conclusion_flow_config_revision > 0) AND (conclusion_workflow_epoch >= 0)))),
    CONSTRAINT record_plan_generated_deliverables_binding_id_check CHECK ((binding_id <> ''::text)),
    CONSTRAINT record_plan_generated_deliverables_check CHECK (((source_node_id = ''::text) = (source_workflow_id = ''::text))),
    CONSTRAINT record_plan_generated_deliverables_check1 CHECK (((source_node_id <> ''::text) OR (source_workflow_epoch = 0))),
    CONSTRAINT record_plan_generated_deliverables_check2 CHECK ((source_id <> deliverable_id)),
    CONSTRAINT record_plan_generated_deliverables_source_config_revision_check CHECK ((source_config_revision > 0)),
    CONSTRAINT record_plan_generated_deliverables_source_workflow_epoch_check CHECK ((source_workflow_epoch >= 0)),
    CONSTRAINT record_plan_generated_deliver_tenant_id_project_id_delivera_key UNIQUE (tenant_id, project_id, deliverable_id),
    CONSTRAINT record_plan_generated_deliverables_pkey PRIMARY KEY (tenant_id, project_id, source_id, source_workflow_epoch, source_node_id, binding_id),
    CONSTRAINT record_plan_generated_delive_tenant_id_project_id_source__fkey1 FOREIGN KEY (tenant_id, project_id, source_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT record_plan_generated_deliver_tenant_id_project_id_deliver_fkey FOREIGN KEY (tenant_id, project_id, deliverable_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_plan_generated_deliver_tenant_id_project_id_source__fkey FOREIGN KEY (tenant_id, project_id, source_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_plan_generated_deliverables_trim_attempt_fkey
    FOREIGN KEY (tenant_id, project_id, source_id, source_node_id, trimmed_node_attempt)
    REFERENCES record_node_attempts(tenant_id, project_id, record_id, node_id, attempt) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE record_plan_schedule_applications (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    id text NOT NULL,
    actor_member_id text NOT NULL,
    receipt jsonb NOT NULL,
    undo_result jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    undone_at timestamp with time zone,
    CONSTRAINT record_plan_schedule_applications_check CHECK (((undone_at IS NULL) = (undo_result IS NULL))),
    CONSTRAINT record_plan_schedule_applications_receipt_check CHECK ((jsonb_typeof(receipt) = 'object'::text)),
    CONSTRAINT record_plan_schedule_applications_undo_result_check CHECK ((jsonb_typeof(undo_result) = 'object'::text)),
    CONSTRAINT record_plan_schedule_applications_pkey PRIMARY KEY (tenant_id, project_id, record_id, id),
    CONSTRAINT record_plan_schedule_applicat_tenant_id_project_id_record__fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE task_template_applications (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    parent_id uuid NOT NULL,
    template_id text NOT NULL,
    id text NOT NULL,
    config_revision bigint NOT NULL,
    request_hash bytea NOT NULL,
    response jsonb NOT NULL,
    CONSTRAINT task_template_applications_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT task_template_applications_response_check CHECK ((jsonb_typeof(response) = 'object'::text)),
    CONSTRAINT task_template_applications_pkey PRIMARY KEY (tenant_id, project_id, parent_id, template_id),
    CONSTRAINT task_template_applications_tenant_id_project_id_id_key UNIQUE (tenant_id, project_id, id),
    CONSTRAINT task_template_applications_tenant_id_project_id_config_rev_fkey FOREIGN KEY (tenant_id, project_id, config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT task_template_applications_tenant_id_project_id_parent_id_fkey FOREIGN KEY (tenant_id, project_id, parent_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_plan_template_date_rules (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    parent_id uuid NOT NULL,
    template_id text NOT NULL,
    source_id uuid NOT NULL,
    source_node_id text NOT NULL,
    source_date text NOT NULL,
    target_id uuid NOT NULL,
    target_node_id text NOT NULL,
    target_date text NOT NULL,
    offset_workdays integer NOT NULL,
    flow_key text,
    flow_config_revision bigint,
    workflow_epoch bigint,
    CONSTRAINT record_plan_template_date_rules_check CHECK ((source_id <> target_id)),
    CONSTRAINT record_plan_template_date_rules_check1 CHECK (((source_node_id <> ''::text) = (source_id = parent_id))),
    CONSTRAINT record_plan_template_date_rules_check2 CHECK (((target_node_id <> ''::text) = (target_id = parent_id))),
    CONSTRAINT record_plan_template_date_rules_check3 CHECK (
CASE
    WHEN ((source_node_id <> ''::text) OR (target_node_id <> ''::text)) THEN ((flow_key IS NOT NULL) AND (flow_config_revision IS NOT NULL) AND (flow_config_revision > 0) AND (workflow_epoch IS NOT NULL) AND (workflow_epoch >= 0))
    ELSE ((flow_key IS NULL) AND (flow_config_revision IS NULL) AND (workflow_epoch IS NULL))
END),
    CONSTRAINT record_plan_template_date_rules_offset_workdays_check CHECK (((offset_workdays >= '-366'::integer) AND (offset_workdays <= 366))),
    CONSTRAINT record_plan_template_date_rules_source_date_check CHECK ((source_date = ANY (ARRAY['start'::text, 'finish'::text]))),
    CONSTRAINT record_plan_template_date_rules_source_node_id_check CHECK (((source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{0,128}$'::text)),
    CONSTRAINT record_plan_template_date_rules_target_date_check CHECK ((target_date = ANY (ARRAY['start'::text, 'finish'::text]))),
    CONSTRAINT record_plan_template_date_rules_target_node_id_check CHECK (((target_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{0,128}$'::text)),
    CONSTRAINT record_plan_template_date_rules_pkey PRIMARY KEY (tenant_id, project_id, parent_id, template_id, source_id, source_node_id, source_date, target_id, target_node_id, target_date),
    CONSTRAINT record_plan_template_date_ru_tenant_id_project_id_parent__fkey1 FOREIGN KEY (tenant_id, project_id, parent_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_plan_template_date_rul_tenant_id_project_id_parent__fkey FOREIGN KEY (tenant_id, project_id, parent_id, template_id) REFERENCES task_template_applications(tenant_id, project_id, parent_id, template_id) ON DELETE CASCADE,
    CONSTRAINT record_plan_template_date_rul_tenant_id_project_id_source__fkey FOREIGN KEY (tenant_id, project_id, source_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_plan_template_date_rul_tenant_id_project_id_target__fkey FOREIGN KEY (tenant_id, project_id, target_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_role_assignments (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    role_id text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT record_role_assignments_pkey PRIMARY KEY (tenant_id, project_id, record_id, role_id, member_id),
    CONSTRAINT record_role_assignments_tenant_id_project_id_member_id_fkey FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id),
    CONSTRAINT record_role_assignments_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id)
);

CREATE TABLE record_workflow_migrations (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    id text NOT NULL,
    type_id text NOT NULL,
    record_revision bigint NOT NULL,
    source_config_revision bigint NOT NULL,
    target_config_revision bigint NOT NULL,
    source_workflow_id text NOT NULL,
    target_workflow_id text NOT NULL,
    source_status_id text NOT NULL,
    target_status_id text NOT NULL,
    actor_member_id text NOT NULL,
    details jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT record_workflow_migrations_details_check CHECK ((jsonb_typeof(details) = 'object'::text)),
    CONSTRAINT record_workflow_migrations_record_revision_check CHECK ((record_revision > 1)),
    CONSTRAINT record_workflow_migrations_pkey PRIMARY KEY (tenant_id, project_id, record_id, id),
    CONSTRAINT record_workflow_migrations_tenant_id_project_id_record_id_r_key UNIQUE (tenant_id, project_id, record_id, record_revision),
    CONSTRAINT record_workflow_migrations_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT record_workflow_migrations_tenant_id_project_id_record_id_fkey FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT record_workflow_migrations_tenant_id_project_id_source_co_fkey1 FOREIGN KEY (tenant_id, project_id, source_config_revision, type_id, source_workflow_id) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT record_workflow_migrations_tenant_id_project_id_source_con_fkey FOREIGN KEY (tenant_id, project_id, source_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    CONSTRAINT record_workflow_migrations_tenant_id_project_id_target_co_fkey1 FOREIGN KEY (tenant_id, project_id, target_config_revision, type_id, target_workflow_id) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key),
    CONSTRAINT record_workflow_migrations_tenant_id_project_id_target_con_fkey FOREIGN KEY (tenant_id, project_id, target_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision)
);

CREATE TABLE record_node_roster_stamps (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    node_id text NOT NULL,
    member_id text NOT NULL,
    stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    PRIMARY KEY (tenant_id,project_id,record_id,flow_config_revision,flow_key,node_id,member_id),
    CONSTRAINT record_node_roster_stamps_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
    REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE record_plan_pending_date_rules (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    flow_config_revision bigint NOT NULL CHECK (flow_config_revision > 0),
    flow_key text NOT NULL,
    binding_revision bigint NOT NULL CHECK (binding_revision > 0),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id),
    CONSTRAINT record_plan_pending_date_rules_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
    REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE record_assignment_clocks (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    role_id text NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    PRIMARY KEY (tenant_id, project_id, record_id, role_id),
    CONSTRAINT record_assignment_clocks_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
    REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE record_field_clocks (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    field_id text NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    changed_at timestamp with time zone NOT NULL,
    PRIMARY KEY (tenant_id, project_id, record_id, field_id),
    CONSTRAINT record_field_clocks_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
    REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE TABLE space_access_policies (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT space_access_policies_revision_check CHECK ((revision > 0)),
    CONSTRAINT space_access_policies_pkey PRIMARY KEY (tenant_id, space_id),
    CONSTRAINT space_access_policies_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id)
);

CREATE TABLE space_access_policy_approvers (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT space_access_policy_approvers_pkey PRIMARY KEY (tenant_id, space_id, member_id),
    CONSTRAINT space_access_policy_approvers_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT space_access_policy_approvers_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES space_access_policies(tenant_id, space_id)
);

CREATE TABLE space_business_line_node_grant_revisions (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    business_line_id text NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT space_business_line_node_grant_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT space_business_line_node_grant_revisions_pkey PRIMARY KEY (tenant_id, space_id, business_line_id),
    CONSTRAINT space_business_line_node_gran_tenant_id_space_id_business__fkey FOREIGN KEY (tenant_id, space_id, business_line_id) REFERENCES space_business_lines(tenant_id, space_id, id)
);

CREATE TABLE space_business_line_node_grants (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    business_line_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL,
    include_descendants boolean NOT NULL,
    CONSTRAINT space_business_line_node_grants_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'super_admin'::text]))),
    CONSTRAINT space_business_line_node_grants_pkey PRIMARY KEY (tenant_id, space_id, business_line_id, member_id),
    CONSTRAINT space_business_line_node_gra_tenant_id_space_id_business__fkey1 FOREIGN KEY (tenant_id, space_id, business_line_id) REFERENCES space_business_line_node_grant_revisions(tenant_id, space_id, business_line_id),
    CONSTRAINT space_business_line_node_grants_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE space_department_grant_revisions (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT space_department_grant_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT space_department_grant_revisions_pkey PRIMARY KEY (tenant_id, space_id),
    CONSTRAINT space_department_grant_revisions_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id)
);

CREATE TABLE tenant_organization_directories (
    tenant_id text NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT tenant_organization_directories_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_organization_directories_pkey PRIMARY KEY (tenant_id),
    CONSTRAINT tenant_organization_directories_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE tenant_departments (
    tenant_id text NOT NULL,
    id text NOT NULL,
    department_key text NOT NULL,
    name text NOT NULL,
    parent_id text,
    active boolean NOT NULL,
    created_at timestamp with time zone DEFAULT statement_timestamp(),
    updated_at timestamp with time zone DEFAULT statement_timestamp(),
    CONSTRAINT tenant_departments_check CHECK ((parent_id <> id)),
    CONSTRAINT tenant_departments_department_key_check CHECK (((department_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT tenant_departments_id_check CHECK (((id COLLATE "C") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT tenant_departments_name_check CHECK (((char_length(btrim(name)) >= 1) AND (char_length(btrim(name)) <= 120))),
    CONSTRAINT tenant_departments_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT tenant_departments_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT tenant_departments_tenant_id_department_key_key UNIQUE (tenant_id, department_key),
    CONSTRAINT tenant_departments_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenant_organization_directories(tenant_id),
    CONSTRAINT tenant_departments_tenant_id_parent_id_fkey FOREIGN KEY (tenant_id, parent_id) REFERENCES tenant_departments(tenant_id, id) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE space_department_grants (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    department_id text NOT NULL,
    role text NOT NULL,
    CONSTRAINT space_department_grants_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'member'::text]))),
    CONSTRAINT space_department_grants_pkey PRIMARY KEY (tenant_id, space_id, department_id, role),
    CONSTRAINT space_department_grants_tenant_id_department_id_fkey FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments(tenant_id, id),
    CONSTRAINT space_department_grants_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES space_department_grant_revisions(tenant_id, space_id)
);

CREATE TABLE space_members (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL,
    node_intent_grant_stamp uuid NOT NULL DEFAULT gen_random_uuid(),
    CONSTRAINT space_members_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'member'::text]))),
    CONSTRAINT space_members_pkey PRIMARY KEY (tenant_id, space_id, member_id),
    CONSTRAINT space_members_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT space_members_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id)
);

CREATE TABLE tenant_department_ancestors (
    tenant_id text NOT NULL,
    ancestor_id text NOT NULL,
    descendant_id text NOT NULL,
    CONSTRAINT tenant_department_ancestors_pkey PRIMARY KEY (tenant_id, ancestor_id, descendant_id),
    CONSTRAINT tenant_department_ancestors_tenant_id_ancestor_id_fkey FOREIGN KEY (tenant_id, ancestor_id) REFERENCES tenant_departments(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT tenant_department_ancestors_tenant_id_descendant_id_fkey FOREIGN KEY (tenant_id, descendant_id) REFERENCES tenant_departments(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE tenant_department_members (
    tenant_id text NOT NULL,
    department_id text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT tenant_department_members_pkey PRIMARY KEY (tenant_id, department_id, member_id),
    CONSTRAINT tenant_department_members_tenant_id_department_id_fkey FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments(tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT tenant_department_members_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE task_dependencies (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    task_id uuid NOT NULL,
    predecessor_id uuid NOT NULL,
    kind text DEFAULT 'finish_to_start'::text NOT NULL,
    schedule_linked boolean DEFAULT true NOT NULL,
    mutation_stamp uuid DEFAULT gen_random_uuid() NOT NULL,
    CONSTRAINT task_dependencies_check CHECK ((task_id <> predecessor_id)),
    CONSTRAINT task_dependencies_kind_check CHECK ((kind = ANY (ARRAY['finish_to_start'::text, 'finish_to_finish'::text]))),
    CONSTRAINT task_dependencies_pkey PRIMARY KEY (tenant_id, project_id, task_id, predecessor_id),
    CONSTRAINT task_dependencies_tenant_id_project_id_predecessor_id_fkey FOREIGN KEY (tenant_id, project_id, predecessor_id) REFERENCES tasks(tenant_id, project_id, id),
    CONSTRAINT task_dependencies_tenant_id_project_id_task_id_fkey FOREIGN KEY (tenant_id, project_id, task_id) REFERENCES tasks(tenant_id, project_id, id)
);

CREATE TABLE tenant_admins (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    granted_at timestamp with time zone DEFAULT now() NOT NULL,
    role text NOT NULL CHECK (role IN ('owner', 'admin')),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    CONSTRAINT tenant_admins_pkey PRIMARY KEY (tenant_id, member_id),
    CONSTRAINT tenant_admins_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE tenant_member_audit_events (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    action text NOT NULL,
    changed_fields text[] NOT NULL,
    occurred_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    CONSTRAINT tenant_member_audit_events_action_check CHECK ((action = ANY (ARRAY['provisioned'::text, 'profile_updated'::text, 'suspended'::text, 'resumed'::text, 'role_changed'::text]))),
    CONSTRAINT tenant_member_audit_events_changed_fields_check CHECK (((cardinality(changed_fields) > 0) AND (array_position(changed_fields, NULL::text) IS NULL) AND (changed_fields <@ ARRAY['status'::text, 'name'::text, 'employeeNo'::text, 'jobTitle'::text, 'employmentType'::text, 'workEmail'::text, 'workPhone'::text, 'tenantRole'::text]))),
    CONSTRAINT tenant_member_audit_events_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_member_audit_events_pkey PRIMARY KEY (tenant_id, member_id, revision),
    CONSTRAINT tenant_member_audit_events_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_member_audit_events_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE tenant_member_reporting_lines (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    manager_id text NOT NULL,
    CONSTRAINT tenant_member_reporting_lines_check CHECK ((member_id <> manager_id)),
    CONSTRAINT tenant_member_reporting_lines_pkey PRIMARY KEY (tenant_id, member_id),
    CONSTRAINT tenant_member_reporting_lines_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenant_organization_directories(tenant_id),
    CONSTRAINT tenant_member_reporting_lines_tenant_id_manager_id_fkey FOREIGN KEY (tenant_id, manager_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_member_reporting_lines_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE tenant_organization_directory_events (
    tenant_id text NOT NULL,
    revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    snapshot jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT tenant_organization_directory_events_check CHECK (((jsonb_typeof(snapshot) = 'object'::text) AND (NOT ((snapshot -> 'revision'::text) IS DISTINCT FROM to_jsonb(revision))) AND (NOT (jsonb_typeof((snapshot -> 'departments'::text)) IS DISTINCT FROM 'array'::text)))),
    CONSTRAINT tenant_organization_directory_events_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_organization_directory_events_pkey PRIMARY KEY (tenant_id, revision),
    CONSTRAINT tenant_organization_directory_ev_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_organization_directory_events_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenant_organization_directories(tenant_id)
);

CREATE TABLE tenant_permission_group_departments (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    department_id text NOT NULL,
    CONSTRAINT tenant_permission_group_departments_pkey PRIMARY KEY (tenant_id, group_id, department_id),
    CONSTRAINT tenant_permission_group_department_tenant_id_department_id_fkey FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments(tenant_id, id),
    CONSTRAINT tenant_permission_group_departments_tenant_id_group_id_fkey FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups(tenant_id, id)
);

CREATE TABLE tenant_permission_group_members (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT tenant_permission_group_members_pkey PRIMARY KEY (tenant_id, group_id, member_id),
    CONSTRAINT tenant_permission_group_members_tenant_id_group_id_fkey FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups(tenant_id, id),
    CONSTRAINT tenant_permission_group_members_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE tenant_permission_group_events (
    tenant_id text NOT NULL,
    group_id text NOT NULL,
    revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    after_state jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT tenant_permission_group_events_after_state_check CHECK ((jsonb_typeof(after_state) = 'object'::text)),
    CONSTRAINT tenant_permission_group_events_check CHECK ((((revision = 1) AND (event_type = 'tenant.permission_group_created'::text)) OR ((revision > 1) AND (event_type = 'tenant.permission_group_updated'::text)))),
    CONSTRAINT tenant_permission_group_events_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_permission_group_events_pkey PRIMARY KEY (tenant_id, group_id, revision),
    CONSTRAINT tenant_permission_group_events_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_permission_group_events_tenant_id_group_id_fkey FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups(tenant_id, id)
);

CREATE TABLE tenant_planning_teams (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    name text NOT NULL,
    visibility text NOT NULL,
    active boolean DEFAULT true NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    cursor_salt uuid DEFAULT gen_random_uuid() NOT NULL,
    created_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    updated_at timestamp with time zone DEFAULT statement_timestamp() NOT NULL,
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    CONSTRAINT tenant_planning_teams_check CHECK ((updated_at >= created_at)),
    CONSTRAINT tenant_planning_teams_cursor_salt_check CHECK ((cursor_salt <> '00000000-0000-0000-0000-000000000000'::uuid)),
    CONSTRAINT tenant_planning_teams_id_check CHECK ((id <> '00000000-0000-0000-0000-000000000000'::uuid)),
    CONSTRAINT tenant_planning_teams_name_check CHECK (((char_length(btrim(name)) >= 1) AND (char_length(btrim(name)) <= 120))),
    CONSTRAINT tenant_planning_teams_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_planning_teams_visibility_check CHECK ((visibility = ANY (ARRAY['spaces'::text, 'members'::text]))),
    CONSTRAINT tenant_planning_teams_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT tenant_planning_teams_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE tenant_planning_team_departments (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    department_id text NOT NULL,
    CONSTRAINT tenant_planning_team_departments_pkey PRIMARY KEY (tenant_id, team_id, department_id),
    CONSTRAINT tenant_planning_team_departments_tenant_id_department_id_fkey FOREIGN KEY (tenant_id, department_id) REFERENCES tenant_departments(tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT tenant_planning_team_departments_tenant_id_team_id_fkey FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams(tenant_id, id)
);

CREATE TABLE tenant_planning_team_members (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    member_id text NOT NULL,
    CONSTRAINT tenant_planning_team_members_pkey PRIMARY KEY (tenant_id, team_id, member_id),
    CONSTRAINT tenant_planning_team_members_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_planning_team_members_tenant_id_team_id_fkey FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams(tenant_id, id)
);

CREATE TABLE tenant_planning_team_events (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    revision bigint NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    event_type text NOT NULL,
    after_state jsonb NOT NULL,
    occurred_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT tenant_planning_team_events_check CHECK (((jsonb_typeof(after_state) = 'object'::text) AND (NOT ((after_state ->> 'id'::text) IS DISTINCT FROM (team_id)::text)) AND (NOT ((after_state -> 'revision'::text) IS DISTINCT FROM to_jsonb(revision))))),
    CONSTRAINT tenant_planning_team_events_check1 CHECK ((((revision = 1) AND (event_type = 'tenant.planning_team_created'::text)) OR ((revision > 1) AND (event_type = 'tenant.planning_team_updated'::text)))),
    CONSTRAINT tenant_planning_team_events_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_planning_team_events_pkey PRIMARY KEY (tenant_id, team_id, revision),
    CONSTRAINT tenant_planning_team_events_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_planning_team_events_tenant_id_team_id_fkey FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams(tenant_id, id)
);

CREATE TABLE tenant_planning_team_spaces (
    tenant_id text NOT NULL,
    team_id uuid NOT NULL,
    space_id text NOT NULL,
    CONSTRAINT tenant_planning_team_spaces_pkey PRIMARY KEY (tenant_id, team_id, space_id),
    CONSTRAINT tenant_planning_team_spaces_tenant_id_space_id_fkey FOREIGN KEY (tenant_id, space_id) REFERENCES spaces(tenant_id, id),
    CONSTRAINT tenant_planning_team_spaces_tenant_id_team_id_fkey FOREIGN KEY (tenant_id, team_id) REFERENCES tenant_planning_teams(tenant_id, id)
);

CREATE TABLE tenant_work_calendar_revisions (
    tenant_id text NOT NULL,
    revision bigint NOT NULL,
    settings jsonb NOT NULL,
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    published_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tenant_work_calendar_daily_work_time_limit_minutes_check CHECK (
CASE
    WHEN (NOT (settings ? 'dailyWorkTimeLimitMinutes'::text)) THEN true
    WHEN ((jsonb_typeof((settings -> 'dailyWorkTimeLimitMinutes'::text)) = 'number'::text) AND (((settings ->> 'dailyWorkTimeLimitMinutes'::text) COLLATE "C") ~ '^[1-9][0-9]{0,3}$'::text)) THEN ((((settings ->> 'dailyWorkTimeLimitMinutes'::text))::integer >= 1) AND (((settings ->> 'dailyWorkTimeLimitMinutes'::text))::integer <= 1440))
    ELSE false
END),
    CONSTRAINT tenant_work_calendar_holiday_region_check CHECK (((NOT (settings ? 'holidayRegion'::text)) OR ((jsonb_typeof((settings -> 'holidayRegion'::text)) = 'string'::text) AND (((settings ->> 'holidayRegion'::text) COLLATE "C") ~ '^[A-Z]{2}(-[A-Z0-9]{1,10})?$'::text)))),
    CONSTRAINT tenant_work_calendar_revisions_revision_check CHECK ((revision > 0)),
    CONSTRAINT tenant_work_calendar_revisions_settings_check CHECK (((jsonb_typeof(settings) = 'object'::text) AND (NOT (jsonb_typeof((settings -> 'workingWeekdays'::text)) IS DISTINCT FROM 'array'::text)) AND (NOT (jsonb_typeof((settings -> 'rules'::text)) IS DISTINCT FROM 'array'::text)))),
    CONSTRAINT tenant_work_calendar_standard_daily_minutes_check CHECK (
CASE
    WHEN ((jsonb_typeof((settings -> 'standardDailyMinutes'::text)) = 'number'::text) AND (((settings ->> 'standardDailyMinutes'::text) COLLATE "C") ~ '^[1-9][0-9]{0,3}$'::text)) THEN ((((settings ->> 'standardDailyMinutes'::text))::integer >= 1) AND (((settings ->> 'standardDailyMinutes'::text))::integer <= 1440))
    ELSE false
END),
    CONSTRAINT tenant_work_calendar_revisions_pkey PRIMARY KEY (tenant_id, revision),
    CONSTRAINT tenant_work_calendar_revisions_tenant_id_actor_member_id_fkey FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT tenant_work_calendar_revisions_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE managed_logins (
    tenant_id text NOT NULL,
    login text NOT NULL,
    user_id uuid NOT NULL UNIQUE,
    PRIMARY KEY (tenant_id, login),
    CHECK ((login COLLATE "C") ~ '^[a-z][a-z0-9._+-]{2,253}$'),
    CONSTRAINT managed_logins_account_fkey FOREIGN KEY (user_id, tenant_id)
        REFERENCES users(id, managed_by_tenant_id)
);

CREATE TABLE account_credential_audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id uuid NOT NULL,
    action text NOT NULL CHECK (action IN ('password_setup_issued', 'password_reset')),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    actor_database_login name NOT NULL DEFAULT SESSION_USER,
    actor_database_role name NOT NULL DEFAULT CURRENT_USER,
    CONSTRAINT account_credential_audit_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE account_contacts (
    user_id uuid NOT NULL,
    kind text NOT NULL,
    normalized_value text NOT NULL,
    verified_at timestamptz NOT NULL,
    PRIMARY KEY (kind, normalized_value),
    CHECK (
        (kind = 'email' AND length(normalized_value) <= 254 AND normalized_value = lower(normalized_value)
            AND normalized_value ~ '^[^@[:space:]]+@[^@[:space:]]+$')
        OR (kind = 'phone' AND (normalized_value COLLATE "C") ~ '^\+[1-9][0-9]{1,14}$')
    ),
    CONSTRAINT account_contacts_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE account_passwords (
    user_id uuid PRIMARY KEY,
    password_hash text,
    password_set_at timestamptz,
    failed_attempts integer NOT NULL DEFAULT 0 CHECK (failed_attempts >= 0),
    locked_until timestamptz,
    CHECK ((password_hash IS NULL) = (password_set_at IS NULL)),
    CHECK (password_hash LIKE '$argon2id$%'),
    CONSTRAINT account_passwords_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE account_setups (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    user_id uuid NOT NULL,
    tenant_id text,
    member_id text,
    issued_by_member_id text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    revoked_at timestamptz,
    CHECK ((tenant_id IS NULL) = (member_id IS NULL) AND (tenant_id IS NOT NULL OR issued_by_member_id IS NULL)),
    CHECK (expires_at > created_at AND (consumed_at IS NULL OR revoked_at IS NULL)),
    CHECK (consumed_at >= created_at AND consumed_at < expires_at),
    CHECK (revoked_at >= created_at),
    CONSTRAINT account_setups_user_id_fkey FOREIGN KEY (user_id) REFERENCES account_passwords(user_id),
    CONSTRAINT account_setups_member_fkey FOREIGN KEY (tenant_id, member_id, user_id)
        REFERENCES tenant_members(tenant_id, id, user_id),
    CONSTRAINT account_setups_issuer_fkey FOREIGN KEY (tenant_id, issued_by_member_id)
        REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE sign_in_transactions (
    state_digest bytea PRIMARY KEY CHECK (octet_length(state_digest) = 32),
    tenant_id text NOT NULL,
    browser_digest bytea NOT NULL CHECK (octet_length(browser_digest) = 32),
    expires_at timestamptz NOT NULL,
    CONSTRAINT sign_in_transactions_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id)
);

CREATE TABLE sign_in_tickets (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    state_digest bytea NOT NULL UNIQUE,
    account_session_digest bytea NOT NULL,
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at = issued_at + interval '60 seconds'),
    emergency boolean NOT NULL DEFAULT false,
    CONSTRAINT sign_in_tickets_state_digest_fkey FOREIGN KEY (state_digest)
        REFERENCES sign_in_transactions(state_digest) ON DELETE CASCADE,
    CONSTRAINT sign_in_tickets_account_session_digest_fkey FOREIGN KEY (account_session_digest)
        REFERENCES account_sessions(digest)
);

CREATE TABLE user_account_audit_events (
    user_id uuid NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    action text NOT NULL,
    previous_status text,
    new_status text NOT NULL,
    occurred_at timestamp with time zone NOT NULL,
    actor_user_id uuid,
    actor_tenant_id text,
    actor_member_id text,
    actor_database_login name DEFAULT SESSION_USER NOT NULL,
    actor_database_role name DEFAULT CURRENT_USER NOT NULL,
    PRIMARY KEY (user_id, revision),
    CONSTRAINT user_account_audit_action CHECK (
        CASE action
            WHEN 'created' THEN previous_status IS NULL AND new_status IN ('active','suspended','closed')
            WHEN 'suspended' THEN previous_status IS NOT DISTINCT FROM 'active' AND new_status = 'suspended'
            WHEN 'reactivated' THEN previous_status IS NOT DISTINCT FROM 'suspended' AND new_status = 'active'
            WHEN 'closed' THEN COALESCE(previous_status IN ('active','suspended'), false) AND new_status = 'closed'
            ELSE false
        END),
    CONSTRAINT user_account_audit_events_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id),
    CONSTRAINT user_account_audit_actor CHECK ((actor_member_id IS NULL OR actor_tenant_id IS NOT NULL)
        AND (actor_user_id IS NULL OR actor_member_id IS NOT NULL))
);

CREATE TABLE work_time_entries (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    id uuid NOT NULL,
    member_id text NOT NULL,
    node_id text DEFAULT ''::text NOT NULL,
    workflow_type_id text DEFAULT ''::text NOT NULL,
    workflow_id text DEFAULT ''::text NOT NULL,
    workflow_config_revision bigint,
    workflow_epoch bigint DEFAULT 0 NOT NULL,
    work_date date NOT NULL,
    minutes integer NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    voided_at timestamp with time zone,
    node_attempt integer,
    CONSTRAINT work_time_entries_description_check CHECK ((char_length(description) <= 2000)),
    CONSTRAINT work_time_entries_minutes_check CHECK (((minutes >= 1) AND (minutes <= 1440))),
    CONSTRAINT work_time_entries_revision_check CHECK ((revision > 0)),
    CONSTRAINT work_time_entries_work_date_check CHECK (((work_date >= '0001-01-01'::date) AND (work_date <= '9999-12-31'::date))),
    CONSTRAINT work_time_entries_workflow_epoch_check CHECK ((workflow_epoch >= 0)),
    CONSTRAINT work_time_entry_node_attempt_check CHECK (((node_attempt IS NULL) OR ((node_id <> ''::text) AND (node_attempt > 0)))),
    CONSTRAINT work_time_entry_node_pin CHECK ((((node_id = ''::text) AND (workflow_type_id = ''::text) AND (workflow_id = ''::text) AND (workflow_config_revision IS NULL) AND (workflow_epoch = 0)) OR (((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND ((workflow_type_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND ((workflow_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text) AND (workflow_config_revision IS NOT NULL) AND (workflow_config_revision > 0)))),
    CONSTRAINT work_time_entries_pkey PRIMARY KEY (tenant_id, id),
    CONSTRAINT work_time_entries_record_fk FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    CONSTRAINT work_time_entries_tenant_id_member_id_fkey FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id),
    CONSTRAINT work_time_entries_tenant_id_project_id_workflow_config_rev_fkey FOREIGN KEY (tenant_id, project_id, workflow_config_revision, workflow_type_id, workflow_id) REFERENCES project_record_flows(tenant_id, project_id, config_revision, type_id, flow_key)
);

CREATE TABLE project_workflow_upgrade_jobs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    definition_revision bigint NOT NULL CHECK (definition_revision > 1),
    actor_member_id text NOT NULL,
    type_id text,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','finished','superseded','blocked')),
    last_record_id uuid,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at timestamp with time zone NOT NULL DEFAULT clock_timestamp(),
    created_at timestamp with time zone NOT NULL DEFAULT clock_timestamp(),
    finished_at timestamp with time zone,
    error_code text,
    PRIMARY KEY (tenant_id, project_id, definition_revision),
    FOREIGN KEY (tenant_id, project_id, definition_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id),
    CHECK ((state = 'pending') = (finished_at IS NULL))
);

CREATE TABLE project_workflow_upgrade_results (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    definition_revision bigint NOT NULL,
    record_id uuid NOT NULL,
    status text NOT NULL CHECK (status IN ('upgraded','needs_confirmation','completed')),
    issues jsonb NOT NULL CHECK (jsonb_typeof(issues) = 'array'),
    PRIMARY KEY (tenant_id, project_id, definition_revision, record_id),
    FOREIGN KEY (tenant_id, project_id, definition_revision) REFERENCES project_workflow_upgrade_jobs(tenant_id, project_id, definition_revision)
);

CREATE TABLE project_template_project_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_ids jsonb NOT NULL CHECK (jsonb_typeof(view_ids) = 'object'),
    group_mappings jsonb NOT NULL CHECK (jsonb_typeof(group_mappings) = 'object'),
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE project_template_upgrade_drafts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    draft_revision bigint NOT NULL CHECK (draft_revision > 0),
    template_id text NOT NULL,
    template_revision bigint NOT NULL CHECK (template_revision > 0),
    base_project_revision bigint NOT NULL CHECK (base_project_revision > 0),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot -> 'definition') IS NOT DISTINCT FROM 'object'),
    conflicts jsonb NOT NULL CHECK (jsonb_typeof(conflicts) = 'array'),
    view_ids jsonb NOT NULL CHECK (jsonb_typeof(view_ids) = 'object'),
    view_base_revisions jsonb NOT NULL CHECK (jsonb_typeof(view_base_revisions) = 'object'),
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id, draft_revision) REFERENCES project_definition_drafts(tenant_id, project_id, revision) ON UPDATE CASCADE ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, base_project_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, template_id, template_revision) REFERENCES project_template_revisions(tenant_id, template_id, revision)
);

CREATE TABLE work_item_type_reuse_components (
    tenant_id text NOT NULL,
    target_project_id text NOT NULL,
    reuse_id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('type','field','role','workflow','form','relation','hierarchyTree','rollup','aggregateField','nodeResource','taskResource','reviewElement')),
    source_id text NOT NULL,
    local_id text NOT NULL,
    local_key text NOT NULL,
    claimed boolean NOT NULL,
    PRIMARY KEY (tenant_id, target_project_id, reuse_id, kind, source_id),
    UNIQUE (tenant_id, target_project_id, kind, local_id),
    FOREIGN KEY (tenant_id, target_project_id, reuse_id) REFERENCES work_item_type_reuses(tenant_id, target_project_id, id)
);

CREATE TABLE record_related_view_settings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    config_revision bigint NOT NULL,
    form_id text NOT NULL,
    view_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    operations jsonb CHECK (operations IS NULL OR jsonb_typeof(operations) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    created_by_member_id text NOT NULL,
    updated_by_member_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, record_id, config_revision, form_id, view_id),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, updated_by_member_id) REFERENCES tenant_members(tenant_id, id),
    CHECK (config_revision > 0 AND updated_at >= created_at),
    CHECK (form_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    CHECK (view_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$')
);

CREATE TABLE metric_board_member_grants (
    tenant_id text NOT NULL,
    board_id uuid NOT NULL,
    project_id text CHECK (project_id <> ''),
    project_scope_key text GENERATED ALWAYS AS (COALESCE(project_id, '')) STORED NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'collaborator')),
    PRIMARY KEY (tenant_id, board_id, member_id),
    CONSTRAINT metric_board_member_grants_board_scope_fk FOREIGN KEY (tenant_id, board_id, project_scope_key)
        REFERENCES metric_boards(tenant_id, id, project_scope_key) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members(tenant_id, project_id, member_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE metric_board_group_grants (
    tenant_id text NOT NULL,
    board_id uuid NOT NULL,
    group_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'collaborator')),
    PRIMARY KEY (tenant_id, board_id, group_id),
    FOREIGN KEY (tenant_id, board_id) REFERENCES metric_boards(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_type_detail_chart_ids (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    chart_key text NOT NULL,
    bindings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(bindings) = 'object'),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, project_id, type_id, chart_key),
    FOREIGN KEY (tenant_id, project_id, type_id) REFERENCES entity_types(tenant_id, project_id, id) ON DELETE CASCADE,
    CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CHECK (chart_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    CONSTRAINT project_type_detail_chart_ids_owner_id_key UNIQUE (tenant_id, project_id, type_id, id)
);

CREATE TABLE metric_chart_snapshot_streams (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    owner_kind text NOT NULL,
    saved_chart_id uuid,
    detail_chart_id uuid,
    anchor_project_id text,
    anchor_type_id text,
    anchor_record_id uuid,
    write_revision bigint NOT NULL CHECK (write_revision > 0),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT metric_chart_snapshot_streams_scope_key UNIQUE NULLS NOT DISTINCT
        (tenant_id, saved_chart_id, detail_chart_id, anchor_project_id, anchor_type_id, anchor_record_id),
    CONSTRAINT metric_chart_snapshot_streams_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT metric_chart_snapshot_streams_owner_check CHECK (
        (owner_kind IN ('panorama_view', 'project_view', 'metric_board') AND saved_chart_id IS NOT NULL
            AND detail_chart_id IS NULL AND anchor_project_id IS NULL AND anchor_type_id IS NULL AND anchor_record_id IS NULL)
        OR (owner_kind = 'work_item_type_detail' AND saved_chart_id IS NULL AND detail_chart_id IS NOT NULL
            AND anchor_project_id IS NOT NULL AND anchor_type_id IS NOT NULL AND anchor_record_id IS NOT NULL)
    ),
    CONSTRAINT metric_chart_snapshot_streams_saved_chart_fk FOREIGN KEY (tenant_id, saved_chart_id, owner_kind)
        REFERENCES metric_charts(tenant_id, id, owner_kind) ON DELETE CASCADE,
    CONSTRAINT metric_chart_snapshot_streams_detail_chart_fk FOREIGN KEY (tenant_id, anchor_project_id, anchor_type_id, detail_chart_id)
        REFERENCES project_type_detail_chart_ids(tenant_id, project_id, type_id, id) ON DELETE CASCADE,
    CONSTRAINT metric_chart_snapshot_streams_anchor_fk FOREIGN KEY (tenant_id, anchor_project_id, anchor_type_id, anchor_record_id)
        REFERENCES records(tenant_id, project_id, type_id, id) ON DELETE CASCADE
);

CREATE TABLE metric_chart_snapshots (
    tenant_id text NOT NULL,
    id uuid NOT NULL,
    stream_id uuid NOT NULL,
    sequence bigint NOT NULL CHECK (sequence > 0),
    captured_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    captured_by_member_id text,
    chart_revision bigint NOT NULL CHECK (chart_revision > 0),
    source_scope text NOT NULL CHECK (source_scope <> ''),
    query_scope text NOT NULL CHECK (query_scope <> ''),
    result jsonb NOT NULL CHECK (jsonb_typeof(result) = 'object'
        AND jsonb_typeof(result->'buckets') IS NOT DISTINCT FROM 'array'
        AND jsonb_typeof(result->'display') IS NOT DISTINCT FROM 'object'),
    proof jsonb NOT NULL CHECK (jsonb_typeof(proof) = 'object'
        AND jsonb_typeof(proof->'projectIds') IS NOT DISTINCT FROM 'array'
        AND jsonb_typeof(proof->'fields') IS NOT DISTINCT FROM 'array'
        AND jsonb_typeof(proof->'records') IS NOT DISTINCT FROM 'array'
        AND jsonb_typeof(proof->'nodes') IS NOT DISTINCT FROM 'array'),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, stream_id, sequence),
    FOREIGN KEY (tenant_id, stream_id) REFERENCES metric_chart_snapshot_streams(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, captured_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (captured_by_member_id),
    CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint)
);

CREATE TABLE platform_admins (
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    granted_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL)
);

CREATE TABLE platform_holiday_calendars (
    region text NOT NULL,
    year integer NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
    PRIMARY KEY (region, year),
    CONSTRAINT platform_holiday_calendars_region_check CHECK ((region COLLATE "C") ~ '^[A-Z]{2}(-[A-Z0-9]{1,10})?$'),
    CONSTRAINT platform_holiday_calendars_year_check CHECK (year >= 1970 AND year <= 2100),
    CONSTRAINT platform_holiday_calendars_revision_check CHECK (revision > 0)
);

CREATE TABLE platform_holiday_calendar_days (
    region text NOT NULL,
    year integer NOT NULL,
    holiday_date date NOT NULL,
    working boolean NOT NULL,
    name text NOT NULL,
    PRIMARY KEY (region, year, holiday_date),
    FOREIGN KEY (region, year) REFERENCES platform_holiday_calendars(region, year) ON DELETE CASCADE,
    CONSTRAINT platform_holiday_calendar_days_year_match CHECK (EXTRACT(YEAR FROM holiday_date)::integer = year),
    CONSTRAINT platform_holiday_calendar_days_name_check CHECK (char_length(btrim(name)) >= 1 AND char_length(btrim(name)) <= 120)
);

CREATE TABLE record_plan_baselines (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    id uuid NOT NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    record_revision bigint NOT NULL CHECK (record_revision > 0),
    rows jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    created_by_member_id text,
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id, id),
    UNIQUE (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (created_by_member_id),
    CONSTRAINT record_plan_baselines_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_plan_baselines_name_check CHECK (char_length(btrim(name)) >= 1 AND char_length(btrim(name)) <= 60),
    CONSTRAINT record_plan_baselines_description_check CHECK (char_length(description) <= 500),
    CONSTRAINT record_plan_baselines_rows_check CHECK (jsonb_typeof(rows) = 'array')
);

CREATE TABLE record_review_issues (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    issue_record_id uuid NOT NULL,
    source_record_id uuid NOT NULL,
    source_node_id text NOT NULL,
    source_node_attempt integer NOT NULL CHECK (source_node_attempt > 0),
    source_flow_config_revision bigint NOT NULL CHECK (source_flow_config_revision > 0),
    source_workflow_id text NOT NULL,
    source_workflow_epoch bigint NOT NULL CHECK (source_workflow_epoch >= 0),
    gate_node_id text NOT NULL,
    gate_workflow_epoch bigint NOT NULL CHECK (gate_workflow_epoch >= source_workflow_epoch),
    gate_from_attempt integer NOT NULL CHECK (gate_from_attempt > 0),
    relation_id text NOT NULL,
    element_record_id uuid,
    raised_by_member_id text,
    raised_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, issue_record_id),
    FOREIGN KEY (tenant_id, project_id, issue_record_id)
        REFERENCES records(tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, source_record_id, source_node_id, source_node_attempt)
        REFERENCES record_node_attempts(tenant_id, project_id, record_id, node_id, attempt) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, source_flow_config_revision)
        REFERENCES project_config_revisions(tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, project_id, element_record_id)
        REFERENCES record_plan_generated_deliverables(tenant_id, project_id, deliverable_id) ON DELETE SET NULL (element_record_id),
    FOREIGN KEY (tenant_id, raised_by_member_id)
        REFERENCES tenant_members(tenant_id, id) ON DELETE SET NULL (raised_by_member_id),
    CHECK (source_record_id <> issue_record_id),
    CHECK (element_record_id IS DISTINCT FROM issue_record_id AND element_record_id IS DISTINCT FROM source_record_id),
    CHECK (source_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    CHECK (gate_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    CHECK (gate_workflow_epoch <> source_workflow_epoch OR
        (gate_node_id, gate_from_attempt) = (source_node_id, source_node_attempt)),
    CHECK (source_workflow_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    CHECK (relation_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$')
);

CREATE TABLE member_review_issue_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind = 'review_issue'),
    project_id text NOT NULL,
    issue_record_id uuid NOT NULL,
    event_id text NOT NULL,
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, event_id, recipient_member_id),
    FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, issue_record_id)
        REFERENCES record_review_issues(tenant_id, project_id, issue_record_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, event_id)
        REFERENCES audit_events(tenant_id, project_id, id)
);

CREATE TABLE search_documents (
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    project_id text,
    object_kind text NOT NULL CHECK (object_kind IN ('work_item', 'view', 'chart', 'dashboard', 'project')),
    object_id text NOT NULL CHECK (object_id <> ''),
    fragment_kind text NOT NULL CHECK (fragment_kind IN ('title', 'description', 'comment')),
    fragment_id text NOT NULL DEFAULT '',
    content text NOT NULL CHECK (char_length(content) BETWEEN 1 AND 4096),
    pinyin text NOT NULL DEFAULT '',
    initials text NOT NULL DEFAULT '',
    UNIQUE NULLS NOT DISTINCT (tenant_id, project_id, object_kind, object_id, fragment_kind, fragment_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    CHECK (project_id <> ''),
    CHECK (object_kind NOT IN ('work_item', 'project') OR project_id IS NOT NULL),
    CHECK (object_kind <> 'project' OR object_id = project_id),
    CHECK ((fragment_kind = 'title') = (fragment_id = '')),
    CHECK (fragment_kind = 'title' OR (object_kind = 'work_item' AND pinyin = '' AND initials = ''))
);

CREATE TABLE search_recent_items (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    project_id text,
    object_kind text NOT NULL CHECK (object_kind IN ('work_item', 'view', 'dashboard')),
    object_id text NOT NULL CHECK (object_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    accessed_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    UNIQUE NULLS NOT DISTINCT (tenant_id, member_id, project_id, object_kind, object_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    CHECK (project_id <> ''),
    CHECK (object_kind <> 'work_item' OR project_id IS NOT NULL)
);

CREATE TABLE record_import_sessions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    type_id text NOT NULL,
    mode text NOT NULL DEFAULT 'create',
    source_format text NOT NULL DEFAULT 'ones',
    file_format text NOT NULL,
    file_name text NOT NULL,
    header_mode text NOT NULL,
    header_rows integer NOT NULL,
    columns jsonb NOT NULL,
    mapping_revision bigint NOT NULL DEFAULT 1,
    status text NOT NULL DEFAULT 'pending',
    total_rows integer NOT NULL DEFAULT 0,
    valid_rows integer NOT NULL DEFAULT 0,
    error_rows integer NOT NULL DEFAULT 0,
    created_rows integer NOT NULL DEFAULT 0,
    updated_rows integer NOT NULL DEFAULT 0,
    unchanged_rows integer NOT NULL DEFAULT 0,
    failed_rows integer NOT NULL DEFAULT 0,
    skipped_rows integer NOT NULL DEFAULT 0,
    preview_hash text,
    preview_config_revision bigint,
    preview_mapping_revision bigint,
    previewed_at timestamptz,
    queued_at timestamptz,
    apply_config_revision bigint,
    apply_idempotency_key text,
    apply_request_hash bytea,
    actor_member_id text,
    actor_application_id text,
    actor_installation_id text,
    actor_scopes text[] NOT NULL DEFAULT '{}'::text[],
    actor_authorization_id bigint,
    actor_request_id text NOT NULL DEFAULT '',
    started_at timestamptz,
    finished_at timestamptz,
    canceled_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    error_code text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    source_date_1904 boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, actor_installation_id, actor_application_id) REFERENCES application_installations(tenant_id, id, application_id) ON DELETE CASCADE,
    CONSTRAINT record_import_sessions_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_import_sessions_type_id_check CHECK ((type_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'),
    CONSTRAINT record_import_sessions_source_format_check CHECK (source_format IN ('ones')),
    CONSTRAINT record_import_sessions_file_format_check CHECK (file_format IN ('csv', 'xlsx')),
    CONSTRAINT record_import_sessions_file_name_check CHECK (char_length(btrim(file_name)) BETWEEN 1 AND 255),
    CONSTRAINT record_import_sessions_header_mode_check CHECK (header_mode IN ('id', 'name')),
    CONSTRAINT record_import_sessions_header_rows_check CHECK (header_rows IN (1, 2)),
    CONSTRAINT record_import_sessions_columns_check CHECK (jsonb_typeof(columns) = 'array'),
    CONSTRAINT record_import_sessions_mapping_revision_check CHECK (mapping_revision > 0),
    CONSTRAINT record_import_sessions_status_check CHECK (status IN ('pending', 'running', 'succeeded', 'partially_succeeded', 'failed', 'canceled')),
    CONSTRAINT record_import_sessions_mode_check CHECK (mode IN ('create', 'update')),
    CONSTRAINT record_import_sessions_counts_check CHECK (
        total_rows >= 0 AND total_rows <= 5000
        AND valid_rows >= 0 AND error_rows >= 0
        AND created_rows >= 0 AND updated_rows >= 0 AND unchanged_rows >= 0
        AND failed_rows >= 0 AND skipped_rows >= 0
        AND created_rows + updated_rows + unchanged_rows + failed_rows + skipped_rows <= total_rows
    ),
    CONSTRAINT record_import_sessions_actor_check CHECK (
        (actor_member_id IS NOT NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
        OR (actor_member_id IS NULL AND actor_application_id IS NOT NULL AND actor_installation_id IS NOT NULL)
    ),
    CONSTRAINT record_import_sessions_authorization_check CHECK (
        CASE WHEN queued_at IS NOT NULL AND actor_installation_id IS NOT NULL
            THEN actor_authorization_id IS NOT NULL AND actor_authorization_id > 0
            ELSE actor_authorization_id IS NULL
        END
    ),
    CONSTRAINT record_import_sessions_preview_check CHECK (
        (preview_config_revision IS NULL OR preview_config_revision > 0)
        AND (preview_mapping_revision IS NULL OR preview_mapping_revision > 0)
        AND (preview_hash IS NULL OR (char_length(preview_hash) = 64 AND preview_config_revision > 0 AND preview_mapping_revision > 0))
    ),
    CONSTRAINT record_import_sessions_idempotency_check CHECK (
        (apply_idempotency_key IS NULL AND apply_request_hash IS NULL)
        OR (apply_idempotency_key IS NOT NULL AND length(apply_idempotency_key) BETWEEN 1 AND 128 AND octet_length(apply_request_hash) = 32)
    ),
    CONSTRAINT record_import_sessions_attempts_check CHECK (attempts >= 0),
    CONSTRAINT record_import_sessions_time_order CHECK (updated_at >= created_at AND expires_at > created_at)
);

CREATE TABLE record_import_rows (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    import_id uuid NOT NULL,
    row_number integer NOT NULL,
    row_index integer NOT NULL,
    raw_cells jsonb NOT NULL,
    preview_valid boolean,
    preview_errors jsonb,
    parent_row_number integer,
    execution_status text NOT NULL DEFAULT 'pending',
    created_record_id uuid,
    error_code text,
    error_column text,
    error_message text,
    processed_at timestamptz,
    preview_target_id uuid,
    preview_digest text,
    PRIMARY KEY (tenant_id, project_id, import_id, row_number),
    UNIQUE (tenant_id, project_id, import_id, row_index),
    FOREIGN KEY (tenant_id, project_id, import_id)
        REFERENCES record_import_sessions(tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, created_record_id)
        REFERENCES records(tenant_id, project_id, id) ON DELETE SET NULL (created_record_id),
    CONSTRAINT record_import_rows_number_check CHECK (row_number > 0 AND row_index > 0 AND row_index <= 5000),
    CONSTRAINT record_import_rows_raw_cells_check CHECK (jsonb_typeof(raw_cells) = 'array'),
    CONSTRAINT record_import_rows_preview_errors_check CHECK (preview_errors IS NULL OR jsonb_typeof(preview_errors) = 'array'),
    CONSTRAINT record_import_rows_parent_row_check CHECK (parent_row_number IS NULL OR (parent_row_number > 0 AND parent_row_number <> row_number)),
    CONSTRAINT record_import_rows_created_record_check CHECK (execution_status = 'created' OR created_record_id IS NULL),
    CONSTRAINT record_import_rows_status_check CHECK (
        execution_status IN ('pending', 'created', 'updated', 'unchanged', 'failed', 'skipped')
    )
);

CREATE TABLE member_record_import_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind = 'record_import_completed'),
    project_id text NOT NULL,
    import_id uuid NOT NULL,
    event_id text NOT NULL,
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, import_id, recipient_member_id),
    FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, import_id)
        REFERENCES record_import_sessions(tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, event_id)
        REFERENCES audit_events(tenant_id, project_id, id)
);

-- Private execution state for member-confirmed workflow actions. The receipt
-- is admitted from the member command; its delivery is independent of state.
CREATE TABLE record_node_intents (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    actor_member_id text NOT NULL,
    operation text NOT NULL CHECK (operation IN ('node_action', 'notification_node_action', 'batch_node_action')),
    idempotency_key text NOT NULL CHECK ((idempotency_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'),
    request_digest bytea NOT NULL CHECK (octet_length(request_digest) = 32),
    project_config_revision bigint NOT NULL CHECK (project_config_revision > 0),
    member_fence bytea NOT NULL CHECK (octet_length(member_fence) = 32),
    item_count integer NOT NULL CHECK (item_count BETWEEN 1 AND 50),
    accepted_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > accepted_at),
    state text NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'applied', 'revoked', 'expired', 'blocked')),
    next_attempt_at timestamptz,
    finished_at timestamptz,
    failures integer NOT NULL DEFAULT 0 CHECK (failures BETWEEN 0 AND 10),
    diagnostic_code text,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, actor_member_id, operation, idempotency_key),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    CHECK (operation = 'batch_node_action' OR item_count = 1),
    CHECK ((state = 'pending') = (next_attempt_at IS NOT NULL)),
    CHECK ((state = 'pending') = (finished_at IS NULL)),
    CHECK (next_attempt_at IS NULL OR next_attempt_at <= expires_at)
);

CREATE TABLE record_node_intent_items (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    intent_id uuid NOT NULL,
    record_id uuid NOT NULL,
    node_id text NOT NULL CHECK ((node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'),
    attempt integer NOT NULL CHECK (attempt > 0),
    authorization_fence bytea NOT NULL CHECK (octet_length(authorization_fence) = 32),
    input jsonb NOT NULL CHECK (jsonb_typeof(input) = 'object'),
    PRIMARY KEY (tenant_id, project_id, intent_id, record_id),
    FOREIGN KEY (tenant_id, project_id, intent_id)
        REFERENCES record_node_intents(tenant_id, project_id, id) ON DELETE CASCADE,
    CHECK (input->>'attempt' IS NOT DISTINCT FROM attempt::text),
    CHECK ((input->>'action') IS NOT NULL AND input->>'action' IN ('confirm', 'return', 'override_confirm'))
);

CREATE TABLE background_job_leases (
    queue_kind text NOT NULL CHECK (queue_kind <> ''),
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    scope_id text NOT NULL,
    job_key text NOT NULL CHECK (job_key <> ''),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    blocked_at timestamptz,
    lease_token uuid,
    leased_until timestamptz,
    failure_code text CHECK (failure_code ~ '^[a-z0-9_]{1,80}$'),
    PRIMARY KEY (queue_kind, tenant_id, scope_id, job_key),
    CHECK ((lease_token IS NULL) = (leased_until IS NULL)),
    CHECK (blocked_at IS NULL OR (lease_token IS NULL AND attempts > 0))
);

CREATE TABLE job_delivery_scopes (
    queue_kind text NOT NULL CHECK (queue_kind IN ('webhook_delivery', 'notification_channel_delivery')),
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    route_key text NOT NULL,
    last_claimed_at timestamptz NOT NULL DEFAULT '-infinity',
    consecutive_timeouts integer NOT NULL DEFAULT 0 CHECK (consecutive_timeouts BETWEEN 0 AND 3),
    blocked_until timestamptz,
    PRIMARY KEY (queue_kind, tenant_id, route_key),
    CHECK (route_key <> '' OR (consecutive_timeouts = 0 AND blocked_until IS NULL))
);

CREATE TABLE file_quotas (
  tenant_id text NOT NULL, project_id text NOT NULL,
  reserved_bytes bigint NOT NULL DEFAULT 0, used_bytes bigint NOT NULL DEFAULT 0,
  derived_bytes bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (tenant_id,project_id),
  FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
  CHECK (reserved_bytes>=0 AND used_bytes>=0),
  CHECK (derived_bytes>=0)
);

CREATE TABLE file_uploads (
  tenant_id text NOT NULL, project_id text NOT NULL, id uuid NOT NULL,
  member_id text, installation_id text, authorization_id bigint,
  idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128),
  UNIQUE NULLS NOT DISTINCT (tenant_id,project_id,member_id,installation_id,authorization_id,idempotency_key),
  original_name text NOT NULL CHECK (octet_length(original_name) BETWEEN 1 AND 255),
  object_key text NOT NULL UNIQUE, mpu_id text,
  size_bytes bigint NOT NULL CHECK (size_bytes>0),
  sha256 bytea CHECK (octet_length(sha256)=32),
  part_bytes integer NOT NULL DEFAULT 16777216 CHECK (part_bytes BETWEEN 5242880 AND 1073741824),
  part_hashes jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(part_hashes)='object'),
  sealed_parts jsonb CHECK (jsonb_typeof(sealed_parts)='array'),
  state text NOT NULL CHECK (state IN ('opening','uploading','sealing','verifying',
    'verified','committed','discarding','discarded')),
  charge text NOT NULL DEFAULT 'reserved' CHECK (charge IN ('reserved','used','released')),
  revision bigint NOT NULL DEFAULT 1 CHECK (revision>0), failure_code text,
  created_at timestamptz NOT NULL DEFAULT now(), expires_at timestamptz NOT NULL,
  verified_at timestamptz, delete_after timestamptz, released_at timestamptz,
  stage_due_at timestamptz NOT NULL DEFAULT now(),
  job_ready_at timestamptz DEFAULT now(),
  derived_bytes bigint NOT NULL DEFAULT 0 CHECK (derived_bytes>=0 AND (derived_bytes=0 OR state='committed')),
  cleanup_derived_bytes bigint NOT NULL DEFAULT 0 CHECK (cleanup_derived_bytes>=0),
  PRIMARY KEY (tenant_id,project_id,id),
  FOREIGN KEY (tenant_id,project_id) REFERENCES file_quotas(tenant_id,project_id),
  FOREIGN KEY (tenant_id,member_id) REFERENCES tenant_members(tenant_id,id),
  FOREIGN KEY (tenant_id,installation_id) REFERENCES application_installations(tenant_id,id),
  CHECK ((member_id IS NULL)<>(installation_id IS NULL)),
  CHECK ((installation_id IS NULL)=(authorization_id IS NULL)),
  CHECK (expires_at>created_at AND expires_at<=created_at+interval '168 hours'),
  CHECK (state NOT IN ('uploading','sealing') OR mpu_id IS NOT NULL),
  CHECK (state NOT IN ('sealing','verifying') OR sealed_parts IS NOT NULL),
  CHECK (state NOT IN ('verified','committed') OR verified_at IS NOT NULL),
  CHECK (state NOT IN ('discarding','discarded') OR delete_after IS NOT NULL),
  CHECK ((state='discarded')=(charge='released') AND (charge='released')=(released_at IS NOT NULL)),
  CHECK (state IN ('discarding','discarded') OR (state='committed')=(charge='used')),
    CONSTRAINT file_uploads_verified_digest_check
    CHECK (state NOT IN ('verified','committed') OR sha256 IS NOT NULL)
);

CREATE TABLE file_objects (
  tenant_id text NOT NULL, project_id text NOT NULL, id uuid NOT NULL,
  use_kind text NOT NULL CHECK (use_kind='attachment'),
  created_at timestamptz NOT NULL DEFAULT now(),
  -- Column-level UPDATE permits row locks without changing business fields.
  runtime_lock boolean CHECK (runtime_lock IS NULL),
  PRIMARY KEY (tenant_id,project_id,id), UNIQUE (tenant_id,project_id,id,use_kind),
  FOREIGN KEY (tenant_id,project_id,id) REFERENCES file_uploads(tenant_id,project_id,id)
);

CREATE TABLE media_runs (
  tenant_id text NOT NULL, project_id text NOT NULL, file_id uuid NOT NULL, id uuid NOT NULL,
  recipe text NOT NULL, generation integer NOT NULL CHECK (generation > 0),
  state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','ready','failed','unsupported')),
  manifest jsonb, output_bytes bigint NOT NULL DEFAULT 0 CHECK (output_bytes>=0),
  attempt_id text, failure_code text, created_at timestamptz NOT NULL DEFAULT now(),
  job_ready_at timestamptz NOT NULL DEFAULT now(), finished_at timestamptz,
  PRIMARY KEY (tenant_id,project_id,id), UNIQUE (tenant_id,project_id,file_id,id),
  UNIQUE (tenant_id,project_id,file_id,recipe,generation),
  FOREIGN KEY (tenant_id,project_id,file_id) REFERENCES file_objects(tenant_id,project_id,id),
  CHECK ((state='queued')=(finished_at IS NULL)),
  CHECK ((state='ready')=(manifest IS NOT NULL) AND (state='ready')=(output_bytes>0)),
  CHECK (manifest IS NULL OR (jsonb_typeof(manifest)='object' AND attempt_id IS NOT NULL)),
  CHECK ((state IN ('failed','unsupported'))=(failure_code IS NOT NULL))
);

-- Durable cleanup obligation, independent of the lifetime of the owning file.
CREATE TABLE media_staging (
  attempt_id text PRIMARY KEY CHECK (attempt_id ~ '^[a-f0-9]{32}$'),
  prefix text NOT NULL UNIQUE, cleanup_after timestamptz NOT NULL
);

CREATE TABLE record_file_bindings (
  tenant_id text NOT NULL, project_id text NOT NULL, record_id uuid NOT NULL, field_id text NOT NULL,
  file_id uuid NOT NULL, use_kind text NOT NULL DEFAULT 'attachment' CHECK (use_kind='attachment'),
  PRIMARY KEY (tenant_id,project_id,file_id),
  FOREIGN KEY (tenant_id,project_id,record_id) REFERENCES records(tenant_id,project_id,id),
  FOREIGN KEY (tenant_id,project_id,file_id,use_kind)
    REFERENCES file_objects(tenant_id,project_id,id,use_kind)
);

CREATE TABLE agent_limits (
    tenant_id text PRIMARY KEY REFERENCES tenants(id),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    max_parallel integer NOT NULL DEFAULT 4 CHECK (max_parallel > 0),
    max_seconds integer NOT NULL DEFAULT 86400 CHECK (max_seconds > 0),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL)
);

CREATE TABLE agent_runtimes (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id uuid NOT NULL,
    name text NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    key_digest bytea NOT NULL UNIQUE CHECK (octet_length(key_digest) = 32),
    key_epoch bigint NOT NULL DEFAULT 1 CHECK (key_epoch > 0),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    instance_id uuid,
    last_seen_at timestamptz,
    capabilities jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(capabilities) = 'object'),
    heartbeat_keys jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(heartbeat_keys) = 'array'
        AND jsonb_array_length(heartbeat_keys) <= 16),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    PRIMARY KEY (tenant_id, id)
);

CREATE TABLE agent_configs (
    tenant_id text NOT NULL,
    agent_id text NOT NULL,
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    runtime_id uuid NOT NULL,
    profile text NOT NULL,
    model text NOT NULL,
    instructions text NOT NULL,
    skills jsonb NOT NULL CHECK (jsonb_typeof(skills) = 'array'),
    mcp jsonb NOT NULL CHECK (jsonb_typeof(mcp) = 'object'),
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    author_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, agent_id, version),
    UNIQUE (tenant_id, agent_id, version, runtime_id),
    FOREIGN KEY (tenant_id, agent_id) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, author_id) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, runtime_id) REFERENCES agent_runtimes(tenant_id, id)
);

CREATE TABLE agents (
    tenant_id text NOT NULL,
    agent_id text NOT NULL,
    current_version bigint NOT NULL DEFAULT 1 CHECK (current_version > 0),
    enabled boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    max_parallel integer NOT NULL DEFAULT 1 CHECK (max_parallel > 0),
    max_seconds integer NOT NULL DEFAULT 86400 CHECK (max_seconds > 0),
    -- Column-level UPDATE permits row locks without changing business fields.
    runtime_lock boolean CHECK (runtime_lock IS NULL),
    PRIMARY KEY (tenant_id, agent_id),
    FOREIGN KEY (tenant_id, agent_id, current_version)
        REFERENCES agent_configs(tenant_id, agent_id, version)
);

CREATE TABLE agent_receipts (
    tenant_id text NOT NULL REFERENCES tenants(id),
    principal text NOT NULL,
    scope text NOT NULL,
    operation text NOT NULL,
    request_key text NOT NULL CHECK (octet_length(request_key) BETWEEN 1 AND 128),
    request_hash bytea NOT NULL CHECK (octet_length(request_hash) = 32),
    outcome jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, principal, scope, operation, request_key)
);

CREATE TABLE agent_audits (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id uuid NOT NULL,
    actor_kind text NOT NULL DEFAULT 'member' CHECK (actor_kind = 'member'),
    actor_id text NOT NULL,
    operation text NOT NULL,
    request_id text NOT NULL,
    target jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, actor_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE agent_runs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    record_id uuid NOT NULL,
    agent_id text NOT NULL,
    triggered_by text NOT NULL CHECK (triggered_by <> agent_id),
    config_version bigint NOT NULL,
    runtime_id uuid NOT NULL,
    config_digest bytea NOT NULL CHECK (octet_length(config_digest) = 32),
    trigger_kind text NOT NULL CHECK (trigger_kind IN ('assignment','mention','manual')),
    source_key text NOT NULL CHECK (source_key COLLATE "C" ~ '^[0-9a-f]{64}$'),
    source_event_id text CHECK (source_event_id <> ''),
    comment_id uuid,
    comment_revision bigint CHECK (comment_revision > 0),
    request_hash bytea CHECK (octet_length(request_hash) = 32),
    instruction text CHECK (octet_length(instruction) BETWEEN 1 AND 8192),
    mode text NOT NULL CHECK (mode IN ('consult','execute')),
    status text NOT NULL CHECK (status IN
        ('queued','claimed','running','waiting_input','completed','failed','cancelled','suspended')),
    reason text,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    last_seq bigint NOT NULL DEFAULT 0 CHECK (last_seq >= 0),
    attempt integer NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    lost_claims integer NOT NULL DEFAULT 0 CHECK (lost_claims >= 0),
    max_seconds integer NOT NULL CHECK (max_seconds > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ready_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    queue_expires_at timestamptz NOT NULL DEFAULT (clock_timestamp() + interval '30 days'),
    deadline_at timestamptz,
    ended_at timestamptz,
    plan_seq bigint
    CONSTRAINT agent_runs_plan_seq_check CHECK (plan_seq > 0),
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, id, runtime_id),
    UNIQUE (tenant_id, project_id, agent_id, trigger_kind, source_key),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records(tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, triggered_by) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, agent_id) REFERENCES agents(tenant_id, agent_id),
    FOREIGN KEY (tenant_id, agent_id, config_version, runtime_id)
        REFERENCES agent_configs(tenant_id, agent_id, version, runtime_id),
    -- Source coordinates survive comment withdrawal and event retention. Never copy comment bodies.
    CHECK ((trigger_kind = 'manual') = (source_event_id IS NULL)),
    CHECK ((trigger_kind = 'manual') = (request_hash IS NOT NULL)),
    CHECK ((trigger_kind = 'manual') = (instruction IS NOT NULL)),
    CHECK ((trigger_kind = 'mention') = (comment_id IS NOT NULL)),
    CHECK ((trigger_kind = 'mention') = (comment_revision IS NOT NULL)),
    CHECK (trigger_kind <> 'mention' OR mode = 'consult'),
    CHECK (trigger_kind <> 'assignment' OR mode = 'execute'),
    CHECK (reason <> 'trigger_denied' OR (trigger_kind <> 'manual' AND status = 'failed' AND attempt = 0)),
    CHECK ((status IN ('completed','failed','cancelled')) = (ended_at IS NOT NULL)),
    CHECK (queue_expires_at > created_at AND (deadline_at IS NULL OR deadline_at > created_at))
);

CREATE TABLE agent_run_activities (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id uuid NOT NULL,
    seq bigint NOT NULL CHECK (seq > 0),
    attempt integer NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    kind text NOT NULL DEFAULT 'state' CHECK (kind IN
        ('state','plan','tool','question','answer','result','error','delivery','progress','stop_confirmed')),
    origin text NOT NULL DEFAULT 'server' CHECK (origin IN ('server','daemon','human')),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, run_id, seq),
    FOREIGN KEY (tenant_id, project_id, run_id) REFERENCES agent_runs(tenant_id, project_id, id)
);

-- jobs is the sole owner of lease expiration. An attempt keeps the exact token for fencing.
CREATE TABLE agent_attempts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id uuid NOT NULL,
    attempt integer NOT NULL CHECK (attempt > 0),
    runtime_id uuid NOT NULL,
    instance_id uuid NOT NULL,
    key_epoch bigint NOT NULL CHECK (key_epoch > 0),
    claim_key uuid NOT NULL,
    lease_token uuid NOT NULL UNIQUE,
    claimed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at timestamptz,
    released_at timestamptz,
    stopped_at timestamptz,
    release_reason text,
    result_code text CHECK (result_code IN ('completed','failed','abandoned','prepare_failed')),
    result_seq bigint,
    heartbeat_seq bigint NOT NULL DEFAULT 0 CHECK (heartbeat_seq >= 0),
    token_epoch bigint NOT NULL DEFAULT 0 CHECK (token_epoch >= 0),
    token_digest bytea UNIQUE,
    token_expires_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, run_id, attempt),
    UNIQUE (tenant_id, runtime_id, claim_key),
    FOREIGN KEY (tenant_id, project_id, run_id, runtime_id)
        REFERENCES agent_runs(tenant_id, project_id, id, runtime_id),
    FOREIGN KEY (tenant_id, project_id, run_id, result_seq)
        REFERENCES agent_run_activities(tenant_id, project_id, run_id, seq),
    CHECK ((result_code IS NULL) = (result_seq IS NULL)),
    CHECK ((token_digest IS NULL) = (token_expires_at IS NULL)),
    CHECK (token_digest IS NULL OR (octet_length(token_digest) = 32 AND token_epoch > 0
        AND started_at IS NOT NULL AND released_at IS NULL))
);

CREATE TABLE agent_questions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id uuid NOT NULL,
    question_seq bigint NOT NULL,
    answer_seq bigint,
    answered_by text,
    PRIMARY KEY (tenant_id, project_id, run_id, question_seq),
    FOREIGN KEY (tenant_id, project_id, run_id, question_seq)
        REFERENCES agent_run_activities(tenant_id, project_id, run_id, seq),
    FOREIGN KEY (tenant_id, project_id, run_id, answer_seq)
        REFERENCES agent_run_activities(tenant_id, project_id, run_id, seq),
    FOREIGN KEY (tenant_id, answered_by) REFERENCES tenant_members(tenant_id, id),
    CHECK ((answer_seq IS NULL) = (answered_by IS NULL)),
    CHECK (answer_seq > question_seq)
);

CREATE TABLE agent_usage (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id uuid NOT NULL,
    attempt integer NOT NULL,
    sample_no bigint NOT NULL CHECK (sample_no > 0),
    input_tokens bigint NOT NULL CHECK (input_tokens >= 0),
    output_tokens bigint NOT NULL CHECK (output_tokens >= 0),
    cost_micros bigint CHECK (cost_micros >= 0),
    currency text CHECK (currency COLLATE "C" ~ '^[A-Z]{3}$'),
    sampled_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, run_id, attempt, sample_no),
    FOREIGN KEY (tenant_id, project_id, run_id, attempt)
        REFERENCES agent_attempts(tenant_id, project_id, run_id, attempt),
    CHECK ((cost_micros IS NULL) = (currency IS NULL))
);

CREATE TABLE member_agent_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('agent_question','agent_completed','agent_failed')),
    project_id text NOT NULL,
    run_id uuid NOT NULL,
    activity_seq bigint NOT NULL,
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, run_id, activity_seq),
    FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications(tenant_id, id, recipient_member_id, kind),
    FOREIGN KEY (tenant_id, project_id, run_id, activity_seq)
        REFERENCES agent_run_activities(tenant_id, project_id, run_id, seq)
);

-- Work item exports that run in the background. The file is in the object
-- store. record_ids, checked_fields and hidden_fields keep what its owner could
-- read when it was written, for the check before a download. Projects and
-- members belong to other services, so there are no foreign keys; both only end
-- logically.
CREATE TABLE record_exports (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    member_id text NOT NULL,
    request jsonb NOT NULL CHECK (jsonb_typeof(request) = 'object'),
    format text NOT NULL CHECK (format IN ('csv', 'xlsx')),
    status text NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'ready', 'failed', 'canceled')),
    attempts smallint NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    exported_rows integer NOT NULL DEFAULT 0 CHECK (exported_rows >= 0),
    total_rows integer CHECK (total_rows >= 0),
    error_code text,
    error_message text,
    object_key text,
    size_bytes bigint CHECK (size_bytes > 0),
    sha256 bytea CHECK (octet_length(sha256) = 32),
    record_ids uuid[],
    checked_fields text[],
    hidden_fields text[],
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    expires_at timestamptz NOT NULL,
    cleanup_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT record_exports_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_exports_result_check CHECK (CASE WHEN status = 'ready'
        THEN num_nonnulls(object_key, size_bytes, sha256, record_ids, checked_fields, hidden_fields) = 6
            AND cardinality(record_ids) = cardinality(hidden_fields)
        ELSE num_nonnulls(object_key, size_bytes, sha256, record_ids, checked_fields, hidden_fields) = 0 END),
    CONSTRAINT record_exports_error_check CHECK ((status = 'failed') = (error_code IS NOT NULL)
        AND (error_code IS NULL) = (error_message IS NULL)),
    CONSTRAINT record_exports_finished_check CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL)),
    CONSTRAINT record_exports_expiry_check CHECK (expires_at > created_at AND cleanup_at <= expires_at)
);

-- Changes of many work items that run in the background. The items and their
-- revisions are fixed when the batch is created. The first tried_items of them
-- are done; rejections names those that could not change. Projects and members
-- belong to other services, so there are no foreign keys.
CREATE TABLE record_batches (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    member_id text NOT NULL,
    action text NOT NULL CHECK (action IN ('update', 'transition', 'archive', 'delete')),
    changes jsonb NOT NULL CHECK (jsonb_typeof(changes) = 'object'),
    item_ids uuid[] NOT NULL,
    item_revisions text[] NOT NULL,
    status text NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'completed', 'failed', 'canceled')),
    attempts smallint NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    tried_items integer NOT NULL DEFAULT 0,
    rejections jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(rejections) = 'array'),
    error_code text,
    error_message text,
    created_at timestamptz NOT NULL DEFAULT now(),
    queued_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT record_batches_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_batches_items_check CHECK (cardinality(item_ids) BETWEEN 1 AND 5000
        AND cardinality(item_revisions) = cardinality(item_ids)),
    CONSTRAINT record_batches_progress_check CHECK (tried_items BETWEEN 0 AND cardinality(item_ids)
        AND jsonb_array_length(rejections) <= tried_items
        AND (status <> 'completed' OR tried_items = cardinality(item_ids))),
    CONSTRAINT record_batches_error_check CHECK ((status = 'failed') = (error_code IS NOT NULL)
        AND (error_code IS NULL) = (error_message IS NULL)),
    CONSTRAINT record_batches_finished_check CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL)),
    CONSTRAINT record_batches_expiry_check CHECK (expires_at > created_at)
);

CREATE TABLE member_personal_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('work_item_assigned', 'work_item_node_assigned', 'work_item_due')),
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    source_id text NOT NULL,
    event_id text,
    event_type text,
    source_node_id text,
    source_node_attempt integer,
    source_flow_key text,
    source_flow_config_revision bigint,
    due_phase text,
    due_date date,
    PRIMARY KEY (tenant_id, project_id, record_id, kind, source_id, recipient_member_id),
    UNIQUE (tenant_id, notification_id, source_id),
    CONSTRAINT member_personal_notifications_header_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications (tenant_id, id, recipient_member_id, kind) ON DELETE CASCADE,
    CONSTRAINT member_personal_notifications_source_id_check CHECK (char_length(source_id) BETWEEN 1 AND 256),
    CONSTRAINT member_personal_notifications_event_check CHECK (
        (kind = 'work_item_due' AND event_id IS NULL AND event_type IS NULL
            AND due_phase IN ('due_soon', 'overdue') AND due_date IS NOT NULL)
        OR (kind IN ('work_item_assigned', 'work_item_node_assigned')
            AND event_id IS NOT NULL AND event_type IS NOT NULL
            AND due_phase IS NULL AND due_date IS NULL)
    ),
    CONSTRAINT member_personal_notifications_node_check CHECK (
        (kind = 'work_item_assigned' AND num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 0)
        OR (kind = 'work_item_node_assigned'
            AND num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 4
            AND (source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND source_node_attempt > 0 AND source_flow_config_revision >= 0)
        OR (kind = 'work_item_due' AND (
            num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 0
            OR (num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 4
                AND (source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
                AND source_node_attempt > 0 AND source_flow_config_revision >= 0)))
    )
);

CREATE TABLE member_notification_preferences (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    muted_kinds text[] NOT NULL DEFAULT '{}'::text[],
    muted_project_ids text[] NOT NULL DEFAULT '{}'::text[],
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now(),
    email_mode text NOT NULL DEFAULT 'off'
        CONSTRAINT member_notification_preferences_email_mode_check
            CHECK (email_mode IN ('off', 'instant', 'daily')),
    email_kinds text[] NOT NULL DEFAULT '{}'::text[]
        CONSTRAINT member_notification_preferences_email_kinds_check
            CHECK (cardinality(email_kinds) <= 50),
    email_time_zone text NOT NULL DEFAULT 'Asia/Shanghai'
        CONSTRAINT member_notification_preferences_email_time_zone_check
            CHECK (char_length(email_time_zone) BETWEEN 1 AND 128),
    email_daily_hour smallint NOT NULL DEFAULT 9
        CONSTRAINT member_notification_preferences_email_daily_hour_check
            CHECK (email_daily_hour BETWEEN 0 AND 23),
    email_since_at timestamptz,
    email_daily_next_at timestamptz,
    email_daily_attempts integer NOT NULL DEFAULT 0
        CONSTRAINT member_notification_preferences_email_daily_attempts_check
            CHECK (email_daily_attempts >= 0),
    email_daily_lease_token uuid,
    email_daily_lease_expires_at timestamptz,
    email_daily_last_attempt_at timestamptz,
    email_sent_day date,
    email_sent_count integer NOT NULL DEFAULT 0
        CONSTRAINT member_notification_preferences_email_sent_count_check
            CHECK (email_sent_count >= 0),
    PRIMARY KEY (tenant_id, member_id),
    CONSTRAINT member_notification_preferences_muted_check CHECK (cardinality(muted_kinds) <= 50 AND cardinality(muted_project_ids) <= 200),
    CONSTRAINT member_notification_preferences_revision_check CHECK (revision > 0),
    CONSTRAINT member_notification_preferences_email_daily_lease_check
        CHECK ((email_daily_lease_token IS NULL) = (email_daily_lease_expires_at IS NULL))
);

-- An organization connects its own OpenID Connect service. A person is known by
-- the connection and the subject, never by an e-mail address.
CREATE TABLE identity_connections (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id uuid NOT NULL,
    name text NOT NULL CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 120),
    issuer text NOT NULL CHECK (octet_length(issuer) BETWEEN 9 AND 512 AND issuer LIKE 'https://%'),
    client_id text NOT NULL CHECK (octet_length(client_id) BETWEEN 1 AND 255),
    secret_sealed bytea,
    status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'disabled')),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    tested_revision bigint CHECK (tested_revision <= revision),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (id)
);

CREATE TABLE external_identities (
    tenant_id text NOT NULL,
    connection_id uuid NOT NULL,
    subject text NOT NULL CHECK (octet_length(subject) BETWEEN 1 AND 255),
    member_id text NOT NULL,
    linked_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    last_login_at timestamptz,
    PRIMARY KEY (connection_id, subject),
    UNIQUE (connection_id, member_id),
    FOREIGN KEY (tenant_id, connection_id) REFERENCES identity_connections(tenant_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

-- One redirect to a sign-in service. It is deleted when the person comes back.
CREATE TABLE connection_sign_ins (
    state_digest bytea PRIMARY KEY CHECK (octet_length(state_digest) = 32),
    browser_digest bytea NOT NULL CHECK (octet_length(browser_digest) = 32),
    tenant_id text NOT NULL,
    connection_id uuid NOT NULL,
    connection_revision bigint NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('sign_in', 'link', 'test')),
    member_id text,
    nonce text NOT NULL,
    verifier_sealed bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    CHECK ((purpose = 'sign_in') = (member_id IS NULL)),
    FOREIGN KEY (tenant_id, connection_id) REFERENCES identity_connections(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE tenant_sign_in_policies (
    tenant_id text PRIMARY KEY REFERENCES tenants(id),
    password_enabled boolean NOT NULL,
    join_mode text NOT NULL CHECK (join_mode IN ('invite_only', 'sso')),
    session_hours integer NOT NULL CHECK (session_hours BETWEEN 1 AND 720),
    revision bigint NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    sso_required boolean NOT NULL DEFAULT false,
    token_max_days integer CHECK (token_max_days BETWEEN 1 AND 365)
);

CREATE TABLE identity_audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL,
    actor_member_id text,
    action text NOT NULL,
    connection_id uuid,
    details jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object'),
    request_id text NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT statement_timestamp()
);

-- Personal daily working minutes and absences of a member, owned by planning.
-- Tenants and members belong to identity, so there are no foreign keys.
CREATE TABLE member_work_times (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    daily_minutes integer,
    absences jsonb NOT NULL DEFAULT '[]'::jsonb,
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id),
    CONSTRAINT member_work_times_daily_minutes_check CHECK (daily_minutes IS NULL OR daily_minutes BETWEEN 1 AND 1440),
    CONSTRAINT member_work_times_absences_check CHECK (jsonb_typeof(absences) = 'array' AND jsonb_array_length(absences) <= 200),
    CONSTRAINT member_work_times_revision_check CHECK (revision > 0)
);

-- Verification code challenges and sealed outbound mail for personal accounts.
CREATE TABLE verification_challenges (
    id uuid PRIMARY KEY,
    purpose text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('email', 'phone')),
    target text NOT NULL,
    user_id uuid REFERENCES users(id),
    code_mac bytea NOT NULL CHECK (octet_length(code_mac) = 32),
    browser_digest bytea NOT NULL CHECK (octet_length(browser_digest) = 32),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 5),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    CHECK (
        (kind = 'email' AND length(target) <= 254 AND target = lower(target)
            AND target ~ '^[^@[:space:]]+@[^@[:space:]]+$')
        OR (kind = 'phone' AND (target COLLATE "C") ~ '^\+[1-9][0-9]{1,14}$')
    ),
    CHECK (purpose <> 'add_contact' OR user_id IS NOT NULL),
    CHECK (expires_at > created_at),
    CHECK (consumed_at IS NULL OR (consumed_at >= created_at AND consumed_at < expires_at)),
    CONSTRAINT verification_challenges_purpose_check
        CHECK (purpose IN ('sign_in', 'reset_password', 'add_contact', 'register', 'emergency'))
);

CREATE TABLE identity_messages (
    id uuid PRIMARY KEY,
    target text NOT NULL CHECK (
        length(target) <= 254 AND target = lower(target)
        AND target ~ '^[^@[:space:]]+@[^@[:space:]]+$'
    ),
    template text NOT NULL,
    payload_sealed bytea NOT NULL CHECK (octet_length(payload_sealed) > 0),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    lease_token uuid,
    leased_until timestamptz,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL,
    CHECK ((lease_token IS NULL) = (leased_until IS NULL)),
    CHECK (expires_at > created_at),
    CONSTRAINT identity_messages_template_check
        CHECK (template IN ('verification_code', 'invitation', 'emergency_access'))
);

-- Organization invitations for personal accounts and the jobs that grant their roles.
CREATE TABLE tenant_invitations (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id uuid NOT NULL,
    target text NOT NULL CHECK (
        length(target) <= 254 AND target = lower(target)
        AND target ~ '^[^@[:space:]]+@[^@[:space:]]+$'
    ),
    role_grants jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(role_grants) = 'array'),
    invited_by_member_id text NOT NULL,
    digest bytea NOT NULL UNIQUE CHECK (octet_length(digest) = 32),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz,
    accepted_member_id text,
    declined_at timestamptz,
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (id),
    FOREIGN KEY (tenant_id, invited_by_member_id) REFERENCES tenant_members(tenant_id, id),
    FOREIGN KEY (tenant_id, accepted_member_id) REFERENCES tenant_members(tenant_id, id),
    CHECK (expires_at > created_at),
    CHECK ((accepted_at IS NULL) = (accepted_member_id IS NULL)),
    CHECK (num_nonnulls(accepted_at, declined_at, revoked_at) <= 1),
    CHECK (accepted_at IS NULL OR (accepted_at >= created_at AND accepted_at < expires_at)),
    CHECK (declined_at IS NULL OR (declined_at >= created_at AND declined_at < expires_at)),
    CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

CREATE TABLE invitation_role_jobs (
    tenant_id text NOT NULL,
    invitation_id uuid NOT NULL,
    inviter_member_id text NOT NULL,
    member_id text NOT NULL,
    role_grants jsonb NOT NULL CHECK (jsonb_typeof(role_grants) = 'array'),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    applied_at timestamptz,
    refused jsonb CHECK (jsonb_typeof(refused) = 'array'),
    PRIMARY KEY (tenant_id, invitation_id),
    CHECK ((applied_at IS NULL) = (refused IS NULL))
);

-- The time every work item spent in each status, for flow metrics (cumulative
-- flow, lead and cycle time). Projects and work items belong to other services,
-- so there are no foreign keys. Queries join records to check visibility.
CREATE TABLE metric_work_item_status_spans (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    seq integer NOT NULL CHECK (seq > 0),
    type_id text NOT NULL CHECK (type_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    status_id text NOT NULL CHECK (status_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    status_category text NOT NULL CHECK (status_category IN ('todo', 'in_progress', 'done')),
    entered_at timestamptz NOT NULL,
    exited_at timestamptz,
    entered_revision bigint NOT NULL CHECK (entered_revision > 0),
    synthetic boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, project_id, record_id, seq),
    CONSTRAINT metric_work_item_status_spans_record_id_check
        CHECK (uuid_extract_version(record_id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT metric_work_item_status_spans_interval_check
        CHECK (exited_at IS NULL OR exited_at >= entered_at)
);

-- How far the spans of a project follow its events. The first pass covers the
-- work items that exist already, in the order of their ids.
CREATE TABLE metric_status_span_progress (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    backfill_after_record_id uuid,
    backfilled_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id)
);

-- Platform registration settings, self-service organization ownership, and registration verification codes.
CREATE TABLE platform_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    registration_open boolean NOT NULL,
    organization_creation text NOT NULL CHECK (organization_creation IN ('any_account', 'platform_admin')),
    allowed_methods text[] NOT NULL CHECK (
        COALESCE(array_ndims(allowed_methods), 0) = 1
        AND cardinality(allowed_methods) BETWEEN 1 AND 3
        AND allowed_methods <@ ARRAY['password', 'code', 'sso']::text[]
        AND allowed_methods && ARRAY['password', 'code']::text[]
    ),
    revision bigint NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_by_user_id uuid REFERENCES users(id)
);

CREATE TABLE tenant_emergency_accounts (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, member_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members(tenant_id, id)
);

CREATE TABLE tenant_domains (
    tenant_id text NOT NULL REFERENCES tenants(id),
    domain text NOT NULL CHECK (
        octet_length(domain) BETWEEN 3 AND 253
        AND domain = lower(domain)
        AND (domain COLLATE "C") ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$'
    ),
    challenge text NOT NULL CHECK (octet_length(challenge) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    verified_at timestamptz,
    last_checked_at timestamptz,
    PRIMARY KEY (tenant_id, domain)
);

CREATE TABLE member_notification_mail_deliveries (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    status text NOT NULL DEFAULT 'leased',
    target_latest_at timestamptz NOT NULL,
    sent_latest_at timestamptz,
    sent_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz,
    lease_token uuid,
    lease_expires_at timestamptz,
    last_attempt_at timestamptz NOT NULL,
    failure_reason text,
    PRIMARY KEY (tenant_id, notification_id),
    FOREIGN KEY (tenant_id, notification_id) REFERENCES member_notifications (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT member_notification_mail_deliveries_status_check CHECK (
        status IN ('leased', 'retrying', 'sent', 'skipped', 'failed')
        AND ((status = 'leased') = (lease_token IS NOT NULL))
        AND ((status = 'leased') = (lease_expires_at IS NOT NULL))
        AND ((status = 'retrying') = (next_attempt_at IS NOT NULL))
    ),
    CONSTRAINT member_notification_mail_deliveries_attempts_check CHECK (attempts >= 0),
    CONSTRAINT member_notification_mail_deliveries_sent_check CHECK ((sent_latest_at IS NULL) = (sent_at IS NULL)),
    CONSTRAINT member_notification_mail_deliveries_reason_check CHECK (failure_reason ~ '^[a-z][a-z0-9_]{0,79}$')
);

-- Scope history of sprint work items: one row per stay of a linked item inside
-- a started sprint, plus its final status category and estimate on completion.
CREATE TABLE sprint_scope_entries (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    sprint_id uuid NOT NULL,
    record_id uuid NOT NULL,
    seq integer NOT NULL CHECK (seq > 0),
    added_at timestamp with time zone NOT NULL,
    initial boolean NOT NULL DEFAULT false,
    removed_at timestamp with time zone,
    estimate_minutes integer,
    final_category text CHECK (final_category IS NULL OR final_category IN ('todo', 'in_progress', 'done', 'terminated')),
    final_estimate_minutes integer,
    PRIMARY KEY (tenant_id, project_id, sprint_id, record_id, seq),
    CONSTRAINT sprint_scope_entries_distinct_records_check CHECK (sprint_id <> record_id),
    CONSTRAINT sprint_scope_entries_interval_check CHECK (removed_at IS NULL OR removed_at >= added_at),
    CONSTRAINT sprint_scope_entries_estimate_check CHECK (estimate_minutes IS NULL OR estimate_minutes >= 0),
    CONSTRAINT sprint_scope_entries_final_estimate_check CHECK (final_estimate_minutes IS NULL OR final_estimate_minutes >= 0),
    CONSTRAINT sprint_scope_entries_final_requires_open_check CHECK (final_category IS NULL OR removed_at IS NULL),
    CONSTRAINT sprint_scope_entries_final_estimate_requires_category_check CHECK (final_estimate_minutes IS NULL OR final_category IS NOT NULL),
    CONSTRAINT sprint_scope_entries_sprint_fkey FOREIGN KEY (tenant_id, project_id, sprint_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT sprint_scope_entries_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

-- Cross-project move provenance: each moved work item keeps its original row
-- terminated in its source project and points to the new work item created in
-- the target project.
CREATE TABLE record_moves (
    tenant_id text NOT NULL,
    source_project_id text NOT NULL,
    source_record_id uuid NOT NULL,
    target_project_id text,
    target_record_id uuid,
    moved_by_member_id text NOT NULL CHECK (moved_by_member_id <> ''),
    moved_at timestamp with time zone NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, source_project_id, source_record_id),
    CONSTRAINT record_moves_target_pair_check CHECK ((target_project_id IS NULL) = (target_record_id IS NULL)),
    CONSTRAINT record_moves_target_unique UNIQUE (tenant_id, target_project_id, target_record_id),
    CONSTRAINT record_moves_distinct_projects_check CHECK (source_project_id IS DISTINCT FROM target_project_id),
    CONSTRAINT record_moves_source_record_fkey FOREIGN KEY (tenant_id, source_project_id, source_record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_moves_target_record_fkey FOREIGN KEY (tenant_id, target_project_id, target_record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE SET NULL (target_project_id, target_record_id)
);

-- Publication removes presets of retired types. Creator attribution survives membership removal.
CREATE TABLE record_presets (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    type_id text NOT NULL CHECK ((type_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'),
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    title text NOT NULL DEFAULT '',
    attributes jsonb NOT NULL DEFAULT '{}'::jsonb,
    revision bigint NOT NULL DEFAULT 1,
    created_by_member_id text NOT NULL CHECK (created_by_member_id <> ''),
    created_at timestamp with time zone NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamp with time zone NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT record_presets_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_presets_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT record_presets_description_check CHECK (char_length(description) <= 1000),
    CONSTRAINT record_presets_title_check CHECK (title = '' OR (title = btrim(title) AND char_length(title) BETWEEN 1 AND 200)),
    CONSTRAINT record_presets_attributes_check CHECK (jsonb_typeof(attributes) = 'object'),
    CONSTRAINT record_presets_revision_check CHECK (revision > 0),
    CONSTRAINT record_presets_timestamp_order CHECK (updated_at >= created_at)
);

CREATE TABLE record_comment_reactions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    comment_id uuid NOT NULL,
    member_id text NOT NULL,
    reaction_key text NOT NULL CHECK (reaction_key IN (
        'thumbs_up', 'thumbs_down', 'heart', 'laugh', 'celebrate', 'confused', 'eyes', 'rocket'
    )),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id, comment_id, reaction_key, member_id),
    CONSTRAINT record_comment_reactions_comment_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id)
        REFERENCES record_comments (tenant_id, project_id, record_id, id) ON DELETE CASCADE
);

-- A purge leaves a cleanup obligation until the worker retires the upload.
CREATE TABLE record_comment_files (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    comment_id uuid,
    file_id uuid NOT NULL,
    position smallint NOT NULL CHECK (position BETWEEN 1 AND 10),
    PRIMARY KEY (tenant_id, project_id, file_id),
    UNIQUE (tenant_id, project_id, record_id, comment_id, position),
    CONSTRAINT record_comment_files_comment_fkey FOREIGN KEY (tenant_id, project_id, record_id, comment_id)
        REFERENCES record_comments (tenant_id, project_id, record_id, id) ON DELETE SET NULL (comment_id)
);

CREATE TABLE project_access_requests (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL CHECK ((id COLLATE "C") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    applicant_member_id text NOT NULL,
    applicant_name text NOT NULL,
    requested_role text NOT NULL CHECK (requested_role IN ('viewer', 'editor')),
    reason text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500),
    idempotency_key text NOT NULL CHECK ((idempotency_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'),
    status text NOT NULL DEFAULT 'pending',
    revision bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    granted_role text CHECK (granted_role IN ('viewer', 'editor')),
    decided_by_member_id text CHECK (decided_by_member_id <> applicant_member_id),
    decided_by_name text,
    decided_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, applicant_member_id, idempotency_key),
    CONSTRAINT project_access_requests_project_fkey FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT project_access_requests_state_check CHECK (
        status IN ('pending', 'approved', 'rejected', 'withdrawn', 'closed')
        AND revision = CASE WHEN status = 'pending' THEN 1 ELSE 2 END
        AND (decided_at IS NULL) = (status = 'pending')
        AND (decided_by_member_id IS NOT NULL) = (status IN ('approved', 'rejected'))
        AND (decided_by_name IS NOT NULL) = (decided_by_member_id IS NOT NULL)
        AND (granted_role IS NOT NULL) = (status = 'approved')
    )
);

-- The inbox owns its delivery state. Project and identity references stay local to the command.
CREATE TABLE member_project_access_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    project_id text NOT NULL,
    request_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    applicant_member_id text NOT NULL,
    status text NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn', 'closed')),
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, request_id, recipient_member_id, kind),
    CONSTRAINT member_project_access_notifications_header_fkey
        FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications (tenant_id, id, recipient_member_id, kind) ON DELETE CASCADE,
    CONSTRAINT member_project_access_notifications_recipient_check CHECK (
        (kind = 'project_access_review' AND recipient_member_id <> applicant_member_id)
        OR (kind = 'project_access_result' AND recipient_member_id = applicant_member_id AND status <> 'pending')
    )
);

-- The address identifies a branch, commit or pull request within a project.
CREATE TABLE record_development_links (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('branch', 'commit', 'pull_request')),
    url text NOT NULL CHECK (octet_length(url) BETWEEN 1 AND 2048),
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 300),
    state text CHECK (state IN ('draft', 'open', 'merged', 'closed')),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id, id),
    CONSTRAINT record_development_links_url_key UNIQUE (tenant_id, project_id, url, record_id),
    CONSTRAINT record_development_links_state_required_check CHECK ((kind = 'pull_request') = (state IS NOT NULL)),
    CONSTRAINT record_development_links_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

-- Messages in their published form. Each destination of an event has its own row.
CREATE TABLE message_outbox (
    tenant_id text NOT NULL,
    source text NOT NULL,
    event_id uuid NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    project_id text,
    headers jsonb NOT NULL CHECK (jsonb_typeof(headers) = 'object'),
    payload bytea NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, source, destination, event_id),
    CONSTRAINT message_outbox_stream_event_key UNIQUE (tenant_id, source, destination, partition_key, event_id)
);

CREATE TABLE message_relay_streams (
    tenant_id text NOT NULL,
    source text NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    PRIMARY KEY (tenant_id, source, destination, partition_key)
);

CREATE TABLE message_relay_queue (
    tenant_id text NOT NULL,
    source text NOT NULL,
    destination text NOT NULL,
    partition_key text NOT NULL,
    stream_sequence bigint NOT NULL CHECK (stream_sequence > 0),
    event_id uuid NOT NULL,
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    trace_parent text,
    trace_state text,
    available_at timestamptz NOT NULL DEFAULT now(),
    lease_token uuid,
    published_at timestamptz,
    blocked_at timestamptz,
    blocked_reason text CHECK (blocked_reason IN ('invalid_metadata', 'invalid_headers', 'invalid_key', 'invalid_payload')),
    PRIMARY KEY (tenant_id, source, destination, partition_key, stream_sequence),
    CONSTRAINT message_relay_queue_event_key UNIQUE (tenant_id, source, destination, event_id),
    CONSTRAINT message_relay_queue_stream_fkey FOREIGN KEY (tenant_id, source, destination, partition_key)
        REFERENCES message_relay_streams (tenant_id, source, destination, partition_key),
    CONSTRAINT message_relay_queue_outbox_fkey FOREIGN KEY (tenant_id, source, destination, partition_key, event_id)
        REFERENCES message_outbox (tenant_id, source, destination, partition_key, event_id),
    CONSTRAINT message_relay_queue_blocked_check CHECK ((blocked_at IS NULL) = (blocked_reason IS NULL)),
    CONSTRAINT message_relay_queue_settled_check CHECK (published_at IS NULL OR blocked_at IS NULL),
    CONSTRAINT message_relay_queue_lease_check CHECK (lease_token IS NULL
        OR (published_at IS NULL AND blocked_at IS NULL AND attempt_count > 0))
);

-- Stream progress survives expiry of individual inbox entries.
CREATE TABLE message_inbox_streams (
    consumer text NOT NULL,
    tenant_id text NOT NULL,
    stream_kind text NOT NULL CHECK (stream_kind IN ('domain', 'project')),
    stream_key text NOT NULL,
    last_sequence bigint NOT NULL DEFAULT 0 CHECK (last_sequence >= 0),
    PRIMARY KEY (consumer, tenant_id, stream_kind, stream_key)
);

CREATE TABLE message_inbox (
    consumer text NOT NULL,
    tenant_id text NOT NULL,
    source text NOT NULL,
    event_id uuid NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    source_sequence bigint NOT NULL CHECK (source_sequence > 0),
    project_id text,
    project_seq bigint CHECK (project_seq > 0),
    processed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, tenant_id, source, event_id),
    CHECK ((project_id IS NULL) = (project_seq IS NULL)),
    UNIQUE (consumer, tenant_id, project_id, project_seq)
);

CREATE TABLE message_quarantine (
    consumer text NOT NULL COLLATE pg_catalog."C",
    cluster_id text NOT NULL COLLATE pg_catalog."C",
    topic_id uuid NOT NULL,
    group_id text NOT NULL COLLATE pg_catalog."C",
    topic text NOT NULL,
    partition integer NOT NULL CHECK (partition >= 0),
    offset_id bigint NOT NULL CHECK (offset_id >= 0),
    reason text NOT NULL CHECK (reason <> ''),
    failures integer NOT NULL CHECK (failures > 0),
    raw_key bytea,
    raw_headers bytea NOT NULL,
    raw_value bytea,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    failed_at timestamptz NOT NULL DEFAULT now(),
    paused boolean NOT NULL DEFAULT false,
    released_at timestamptz,
    CHECK (NOT paused OR released_at IS NULL),
    PRIMARY KEY (consumer, cluster_id, topic_id, group_id, partition, offset_id),
    CONSTRAINT message_quarantine_partition_fkey FOREIGN KEY (consumer, cluster_id, topic_id, group_id, partition)
        REFERENCES message_offsets (consumer, cluster_id, topic_id, group_id, partition)
);

-- Foreign keys that close cycles between tables.
ALTER TABLE users
    ADD CONSTRAINT users_managed_membership_fkey FOREIGN KEY (managed_by_tenant_id, id)
        REFERENCES tenant_members(tenant_id, user_id) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE tenants
    ADD CONSTRAINT tenants_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES users(id);

ALTER TABLE projects
    ADD CONSTRAINT projects_tenant_id_id_current_config_revision_fkey FOREIGN KEY (tenant_id, id, current_config_revision) REFERENCES project_config_revisions(tenant_id, project_id, revision);

ALTER TABLE projects
    ADD CONSTRAINT projects_template_revision_fk FOREIGN KEY (tenant_id, template_id, template_revision) REFERENCES project_template_revisions(tenant_id, template_id, revision);

ALTER TABLE project_templates
    ADD CONSTRAINT project_template_current_revision_fk FOREIGN KEY (tenant_id, id, current_revision) REFERENCES project_template_revisions(tenant_id, template_id, revision);

ALTER TABLE automation_rules
    ADD CONSTRAINT automation_rules_tenant_id_project_id_id_current_revision_fkey FOREIGN KEY (tenant_id, project_id, id, current_revision) REFERENCES automation_rule_revisions(tenant_id, project_id, rule_id, revision) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE automation_runs
    ADD CONSTRAINT automation_runs_tenant_id_project_id_trigger_event_id_fkey FOREIGN KEY (tenant_id, project_id, trigger_event_id) REFERENCES audit_events(tenant_id, project_id, id);

ALTER TABLE audit_events
    ADD CONSTRAINT audit_events_cross_space_sync_job_fk FOREIGN KEY (tenant_id, project_id, cross_space_sync_record_id, actor_cross_space_sync_job_id) REFERENCES cross_space_sync_jobs(tenant_id, target_project_id, target_record_id, id);

COMMENT ON COLUMN tenant_members.name IS 'Name within this tenant. Optional for human members and required for agents.';

COMMENT ON COLUMN users.name IS 'Full account name.';

COMMENT ON COLUMN users.nickname IS 'Optional nickname chosen separately from the full account name.';

CREATE VIEW active_spaces WITH (security_invoker='true') AS
 SELECT tenant_id,
    id,
    name,
    icon_key,
    base_time_zone,
    show_late_nodes,
    settings_revision,
    created_at,
    updated_at,
    lifecycle_revision
   FROM spaces
  WHERE (deleted_at IS NULL);

CREATE VIEW active_projects WITH (security_invoker='true') AS
 SELECT project.tenant_id,
    project.id,
    project.name,
    project.space_id,
    project.current_config_revision,
    project.template_id,
    project.template_revision,
    project.created_at,
    project.updated_at,
    project.lifecycle_revision,
    project.search_metadata_changed_at
   FROM (projects project
     JOIN active_spaces space ON (((space.tenant_id = project.tenant_id) AND (space.id = project.space_id))))
  WHERE (project.deleted_at IS NULL);

CREATE VIEW runtime_table_write_policy AS
 SELECT relation_name,
    update_column
   FROM ( VALUES ('account_credential_audit_events'::name,NULL::name), ('agent_audits'::name,NULL::name), ('agent_configs'::name,NULL::name), ('agent_receipts'::name,NULL::name), ('agent_run_activities'::name,NULL::name), ('agent_usage'::name,NULL::name), ('application_management_audit'::name,NULL::name), ('audit_events'::name,NULL::name), ('automation_rule_revisions'::name,NULL::name), ('cross_space_event_authorizations'::name,NULL::name), ('event_outbox'::name,'cross_space_authorizations_captured'::name), ('message_outbox'::name,NULL::name), ('project_config_revisions'::name,NULL::name), ('project_record_flows'::name,NULL::name), ('project_template_lifecycle_audit'::name,NULL::name), ('project_template_revisions'::name,NULL::name), ('record_node_personal_plan_revisions'::name,NULL::name), ('record_plan_revisions'::name,NULL::name), ('record_workflow_migrations'::name,NULL::name), ('space_audit_events'::name,NULL::name), ('space_event_outbox'::name,NULL::name), ('tenant_member_audit_events'::name,NULL::name), ('tenant_organization_directory_events'::name,NULL::name), ('tenant_permission_group_events'::name,NULL::name), ('tenant_planning_team_events'::name,NULL::name), ('tenant_work_calendar_revisions'::name,NULL::name), ('user_account_audit_events'::name,NULL::name)) policy(relation_name, update_column);

CREATE VIEW tenant_permission_group_effective_members AS
 SELECT tenant_permission_group_members.tenant_id,
    tenant_permission_group_members.group_id,
    tenant_permission_group_members.member_id
   FROM tenant_permission_group_members
UNION
 SELECT binding.tenant_id,
    binding.group_id,
    member.member_id
   FROM ((tenant_permission_group_departments binding
     JOIN tenant_department_ancestors ancestor ON (((ancestor.tenant_id = binding.tenant_id) AND (ancestor.ancestor_id = binding.department_id))))
     JOIN tenant_department_members member ON (((member.tenant_id = ancestor.tenant_id) AND (member.department_id = ancestor.descendant_id))));

CREATE VIEW tenant_planning_team_effective_members AS
 SELECT roster.tenant_id,
    roster.team_id,
    roster.member_id
   FROM (( SELECT tenant_planning_team_members.tenant_id,
            tenant_planning_team_members.team_id,
            tenant_planning_team_members.member_id
           FROM tenant_planning_team_members
        UNION
         SELECT origin.tenant_id,
            origin.team_id,
            member_1.member_id
           FROM ((tenant_planning_team_departments origin
             JOIN tenant_department_ancestors lineage ON (((lineage.tenant_id = origin.tenant_id) AND (lineage.ancestor_id = origin.department_id))))
             JOIN tenant_department_members member_1 ON (((member_1.tenant_id = lineage.tenant_id) AND (member_1.department_id = lineage.descendant_id))))) roster
     JOIN tenant_members member ON (((member.tenant_id = roster.tenant_id) AND (member.id = roster.member_id))))
  WHERE (member.disabled_at IS NULL);

CREATE VIEW space_effective_members AS
SELECT membership.tenant_id, membership.space_id, membership.member_id,
    CASE WHEN bool_or(membership.role = 'admin') THEN 'admin' ELSE 'member' END AS role
FROM (
    SELECT tenant_id, space_id, member_id, role
    FROM space_members
    UNION ALL
    SELECT grant_rule.tenant_id, grant_rule.space_id, department_member.member_id, grant_rule.role
    FROM space_department_grants grant_rule
    JOIN tenant_department_ancestors lineage
        ON (lineage.tenant_id, lineage.ancestor_id) = (grant_rule.tenant_id, grant_rule.department_id)
    JOIN tenant_department_members department_member
        ON (department_member.tenant_id, department_member.department_id) = (lineage.tenant_id, lineage.descendant_id)
) membership
JOIN tenant_members member ON (member.tenant_id, member.id) = (membership.tenant_id, membership.member_id)
LEFT JOIN users account ON account.id = member.user_id
WHERE member.disabled_at IS NULL AND (member.user_id IS NULL OR account.status = 'active')
GROUP BY membership.tenant_id, membership.space_id, membership.member_id;

CREATE INDEX member_comment_mention_notifications_comment_scope ON member_comment_mention_notifications
    (tenant_id, project_id, record_id, comment_id, recipient_member_id);

CREATE INDEX record_followers_by_member ON record_followers (tenant_id, member_id, project_id, record_id);

CREATE INDEX notification_channels_active_by_space ON notification_channels (tenant_id, space_id, name, id) WHERE deleted_at IS NULL;

CREATE INDEX notification_channel_deliveries_due ON notification_channel_deliveries (COALESCE(next_attempt_at, lease_expires_at), id)
    WHERE status IN ('pending', 'leased', 'retrying');

CREATE INDEX notification_channel_deliveries_unsettled_channel ON notification_channel_deliveries (tenant_id, space_id, channel_id)
    WHERE status IN ('pending', 'leased', 'retrying');

CREATE INDEX notification_channel_deliveries_leased_routes
    ON notification_channel_deliveries (tenant_id, lease_expires_at, space_id, channel_id) WHERE status = 'leased';

CREATE INDEX project_config_revisions_definition_versions ON project_config_revisions (tenant_id, project_id, revision)
    WHERE (revision = 1 OR definition_draft_revision IS NOT NULL);

CREATE UNIQUE INDEX record_plan_generated_deliverables_element_key ON record_plan_generated_deliverables
    (tenant_id, project_id, source_id, source_workflow_epoch, source_node_id, element_key) WHERE element_key <> '';

CREATE INDEX application_installations_by_tenant ON application_installations USING btree (tenant_id, created_at, id);

CREATE INDEX users_by_creator ON users USING btree (created_by_user_id) WHERE created_by_user_id IS NOT NULL;

CREATE INDEX application_project_grants_by_project ON application_project_grants USING btree (tenant_id, project_id, installation_id);

CREATE INDEX application_tokens_by_installation ON application_access_tokens USING btree (tenant_id, installation_id, expires_at);

CREATE INDEX applications_by_tenant ON applications USING btree (tenant_id, created_at, id);

CREATE INDEX audit_events_automation_causation_run ON audit_events USING btree (tenant_id, caused_by_automation_project_id, caused_by_automation_run_id) WHERE (caused_by_automation_run_id IS NOT NULL);

CREATE INDEX audit_events_by_resource ON audit_events USING btree (tenant_id, project_id, resource_type, resource_id, occurred_at);

CREATE INDEX audit_events_cross_space_flow_status ON audit_events USING btree (tenant_id, project_id, resource_id, resource_revision) WHERE ((resource_type = 'work_item'::text) AND (event_type = ANY (ARRAY['work_item.status_changed'::text, 'work_item.workflow_migrated'::text])));

CREATE UNIQUE INDEX audit_events_cross_space_sync_assignee_refill ON audit_events USING btree (tenant_id, actor_cross_space_sync_job_id, ((details ->> 'nodeId'::text))) WHERE ((actor_cross_space_sync_job_id IS NOT NULL) AND (event_type = 'work_item.node_assignees_changed'::text));

CREATE UNIQUE INDEX audit_events_cross_space_sync_job ON audit_events USING btree (tenant_id, actor_cross_space_sync_job_id, event_type) WHERE ((actor_cross_space_sync_job_id IS NOT NULL) AND (event_type <> ALL (ARRAY['work_item.node_activated'::text, 'work_item.node_assignees_changed'::text])));

CREATE INDEX audit_events_node_attempt_origin ON audit_events USING btree (tenant_id, project_id, resource_id, event_type, ((details ->> 'nodeId'::text)), ((details ->> 'attempt'::text)), resource_revision DESC, id DESC) WHERE ((resource_type = 'work_item'::text) AND (event_type = ANY (ARRAY['work_item.node_activated'::text, 'work_item.node_completed'::text])));

CREATE INDEX audit_events_record_comment_history ON audit_events USING btree (tenant_id, project_id, ((details ->> 'recordId'::text)), occurred_at DESC, id DESC) WHERE (resource_type = 'record_comment'::text);

CREATE INDEX audit_events_sync_record_changes ON audit_events USING btree (tenant_id, project_id, resource_id, resource_revision) WHERE ((resource_type = 'work_item'::text) AND (event_type = 'work_item.updated'::text) AND (private_changes IS NOT NULL));

CREATE INDEX audit_link_source_history ON audit_events USING btree (tenant_id, project_id, ((details ->> 'sourceId'::text)), occurred_at DESC, id DESC) WHERE ((resource_type = 'record_link'::text) AND (event_type = ANY (ARRAY['work_item.linked'::text, 'work_item.unlinked'::text])));

CREATE INDEX audit_link_target_history ON audit_events USING btree (tenant_id, project_id, ((details ->> 'targetId'::text)), occurred_at DESC, id DESC) WHERE ((resource_type = 'record_link'::text) AND (event_type = ANY (ARRAY['work_item.linked'::text, 'work_item.unlinked'::text])));

CREATE INDEX audit_record_history ON audit_events USING btree (tenant_id, project_id, resource_id, occurred_at DESC, id DESC) WHERE (resource_type = 'work_item'::text);

CREATE INDEX automation_collection_batches_by_rule ON automation_collection_batches USING btree (tenant_id, project_id, rule_id, occurrence_date DESC, id DESC);

CREATE UNIQUE INDEX automation_collection_batches_one_open_per_rule ON automation_collection_batches USING btree (tenant_id, project_id, rule_id) WHERE (status = 'running'::text);

CREATE INDEX automation_collection_batches_open ON automation_collection_batches USING btree (tenant_id, project_id, scheduled_for, id) WHERE (status = 'running'::text);

CREATE INDEX automation_deadline_series_next ON automation_deadline_series USING btree (tenant_id, project_id, rule_id, generation, next_local_date) WHERE (next_local_date IS NOT NULL);

CREATE INDEX automation_record_date_values_due ON automation_record_date_values USING btree (tenant_id, project_id, type_id, field_id, value_date, record_id);

CREATE INDEX automation_record_node_dates_by_due ON automation_record_node_dates USING btree (tenant_id, project_id, flow_key, due_date, record_id, node_id) WHERE (due_date IS NOT NULL);

CREATE INDEX automation_record_node_dates_by_start ON automation_record_node_dates USING btree (tenant_id, project_id, flow_key, start_date, record_id, node_id) WHERE (start_date IS NOT NULL);

CREATE INDEX automation_runs_by_rule ON automation_runs USING btree (tenant_id, project_id, rule_id, trigger_position DESC, id DESC);

CREATE UNIQUE INDEX automation_runs_collection_batch_source ON automation_runs USING btree (tenant_id, project_id, collection_batch_id, source_record_id) WHERE (collection_batch_id IS NOT NULL);

CREATE UNIQUE INDEX automation_runs_schedule_occurrence ON automation_runs
    (tenant_id, project_id, rule_id, schedule_generation, occurrence_date) WHERE schedule_generation IS NOT NULL;

CREATE INDEX cross_project_node_start_jobs_ready ON cross_project_node_start_jobs USING btree (ready_at, id);

CREATE INDEX cross_project_node_start_jobs_target ON cross_project_node_start_jobs USING btree (tenant_id, project_id, record_id);

CREATE INDEX cross_project_plan_date_rules_by_source ON cross_project_plan_date_rules USING btree (tenant_id, source_project_id, source_record_id, source_node_id);

CREATE INDEX cross_project_plan_date_rules_by_source_root ON cross_project_plan_date_rules USING btree (tenant_id, source_project_id, source_root_record_id, id);

CREATE INDEX cross_project_plan_date_rules_by_target_root ON cross_project_plan_date_rules USING btree (tenant_id, target_project_id, target_root_record_id, id);

CREATE INDEX cross_project_plan_dependencies_by_predecessor ON cross_project_plan_dependencies USING btree (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_node_id);

CREATE INDEX cross_project_plan_dependencies_by_predecessor_root ON cross_project_plan_dependencies USING btree (tenant_id, predecessor_project_id, predecessor_root_record_id, id);

CREATE INDEX cross_project_plan_dependencies_by_target_root ON cross_project_plan_dependencies USING btree (tenant_id, target_project_id, target_root_record_id, id);

CREATE INDEX cross_project_plan_schedule_links_by_predecessor ON cross_project_plan_dependencies USING btree (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_node_id) WHERE schedule_linked;

CREATE INDEX cross_project_plan_schedule_links_by_target ON cross_project_plan_dependencies USING btree (tenant_id, target_project_id, target_record_id, target_node_id) WHERE schedule_linked;

CREATE INDEX cross_space_record_links_by_source ON cross_space_record_links USING btree (tenant_id, source_project_id, source_record_id, id);

CREATE INDEX cross_space_record_links_by_target ON cross_space_record_links USING btree (tenant_id, target_project_id, target_record_id, id);

CREATE INDEX cross_space_record_links_target_cardinality ON cross_space_record_links USING btree (tenant_id, relation_id, target_project_id, target_record_id);

CREATE INDEX cross_space_relations_by_source ON cross_space_relations USING btree (tenant_id, source_space_id, id);

CREATE INDEX cross_space_relations_by_source_project ON cross_space_relations USING btree (tenant_id, source_project_id) WHERE (source_project_id IS NOT NULL);

CREATE INDEX cross_space_relations_by_target ON cross_space_relations USING btree (tenant_id, target_space_id, id);

CREATE INDEX cross_space_relations_by_target_project ON cross_space_relations USING btree (tenant_id, target_project_id) WHERE (target_project_id IS NOT NULL);

CREATE UNIQUE INDEX cross_space_relations_live_name ON cross_space_relations USING btree (tenant_id, source_space_id, source_project_id, source_type_id, target_space_id, target_project_id, target_type_id, name) WHERE (state <> 'revoked'::text);

CREATE INDEX cross_space_sync_jobs_direction_receipts ON cross_space_sync_jobs USING btree (tenant_id, relation_id, direction, created_at DESC, id DESC);

CREATE INDEX cross_space_sync_jobs_due ON cross_space_sync_jobs USING btree (next_attempt_at, created_at, tenant_id, id) WHERE (status = 'pending'::text);

CREATE INDEX cross_space_sync_jobs_target ON cross_space_sync_jobs USING btree (tenant_id, target_project_id, target_record_id, created_at DESC, id DESC);

CREATE UNIQUE INDEX cross_space_sync_jobs_target_event_edge_rule_key ON cross_space_sync_jobs USING btree (tenant_id, target_event_id, edge_id, direction, workflow_rule_id, target_node_id, target_node_attempt) WHERE (target_event_id IS NOT NULL);

CREATE INDEX event_outbox_by_automation_trigger ON event_outbox USING btree (tenant_id, project_id, event_type, "position") WHERE customer_visible;

CREATE INDEX event_outbox_by_project ON event_outbox USING btree (tenant_id, project_id, "position");

CREATE UNIQUE INDEX event_log_positions_outbox_position ON event_log_positions USING btree (scope_kind, outbox_position) WHERE (outbox_position IS NOT NULL);

CREATE INDEX event_log_positions_project_type_sequence ON event_log_positions USING btree (tenant_id, scope_id, event_type, stream_sequence) WHERE (scope_kind = 'project'::text);

CREATE INDEX event_subscriptions_by_grant ON event_subscriptions USING btree (tenant_id, installation_id, project_id) WHERE (state <> 'revoked'::text);

CREATE INDEX event_subscriptions_by_project ON event_subscriptions USING btree (tenant_id, project_id, created_at, id);

CREATE INDEX event_webhook_due ON event_webhook_deliveries USING btree (COALESCE(next_attempt_at, lease_expires_at), outbox_position, id) WHERE (status = ANY (ARRAY['pending'::text, 'retrying'::text, 'leased'::text]));

CREATE INDEX event_webhook_deliveries_leased_routes
    ON event_webhook_deliveries (tenant_id, lease_expires_at, subscription_id) WHERE status = 'leased';

CREATE UNIQUE INDEX idempotency_keys_installations ON idempotency_keys USING btree (tenant_id, project_id, installation_id, operation, key) WHERE (installation_id IS NOT NULL);

CREATE UNIQUE INDEX idempotency_keys_members ON idempotency_keys USING btree (tenant_id, project_id, member_id, operation, key, record_id) NULLS NOT DISTINCT WHERE (member_id IS NOT NULL);

CREATE INDEX member_access_tokens_by_member ON member_access_tokens USING btree (tenant_id, member_id, created_at);

CREATE INDEX member_notifications_recipient_chronology ON member_notifications USING btree (tenant_id, recipient_member_id, latest_at DESC, id DESC);

CREATE INDEX member_notifications_recipient_unread ON member_notifications USING btree (tenant_id, recipient_member_id, latest_at DESC, id DESC) WHERE (read_at IS NULL);

CREATE INDEX member_sessions_active_by_member ON member_sessions USING btree (tenant_id, member_id) WHERE (revoked_at IS NULL);

CREATE INDEX member_sessions_by_expiry ON member_sessions USING btree (expires_at);

CREATE INDEX module_defs_by_default_view ON module_defs USING btree (tenant_id, project_id, default_view_id) WHERE (default_view_id IS NOT NULL);

CREATE UNIQUE INDEX one_active_app_installation_per_tenant ON application_installations USING btree (tenant_id, application_id) WHERE (revoked_at IS NULL);

CREATE INDEX metric_charts_by_panorama_view ON metric_charts (tenant_id, panorama_view_id);

CREATE INDEX metric_charts_active_panorama ON metric_charts (tenant_id, panorama_view_id, name COLLATE "C", id)
    WHERE owner_kind = 'panorama_view' AND deleted_at IS NULL;

CREATE INDEX metric_charts_deleted_panorama ON metric_charts (tenant_id, panorama_view_id, deleted_at DESC, id DESC)
    WHERE owner_kind = 'panorama_view' AND deleted_at IS NOT NULL;

CREATE INDEX metric_charts_by_project_view ON metric_charts (tenant_id, project_id, project_view_id);

CREATE INDEX metric_charts_active_project_view ON metric_charts (tenant_id, project_id, project_view_id, name COLLATE "C", id)
    WHERE owner_kind = 'project_view' AND deleted_at IS NULL;

CREATE INDEX metric_charts_deleted_project_view ON metric_charts (tenant_id, project_id, project_view_id, deleted_at DESC, id DESC)
    WHERE owner_kind = 'project_view' AND deleted_at IS NOT NULL;

CREATE INDEX metric_charts_by_board ON metric_charts (tenant_id, metric_board_id) WHERE metric_board_id IS NOT NULL;

CREATE INDEX metric_charts_active_board ON metric_charts (tenant_id, metric_board_id, name COLLATE "C", id)
    WHERE owner_kind = 'metric_board' AND deleted_at IS NULL;

CREATE INDEX metric_charts_deleted_board ON metric_charts (tenant_id, metric_board_id, deleted_at DESC, id DESC)
    WHERE owner_kind = 'metric_board' AND deleted_at IS NOT NULL;

CREATE INDEX panorama_view_group_grants_by_group ON panorama_view_group_grants USING btree (tenant_id, group_id, view_id);

CREATE INDEX panorama_view_member_grants_by_member ON panorama_view_member_grants USING btree (tenant_id, member_id, view_id);

CREATE INDEX panorama_view_records_by_record ON panorama_view_records USING btree (tenant_id, project_id, record_id, view_id);

CREATE INDEX panorama_views_by_deletion ON panorama_views USING btree (tenant_id, space_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);

CREATE INDEX panorama_views_by_owner ON panorama_views USING btree (tenant_id, created_by_member_id) WHERE (visibility = 'private'::text);

CREATE INDEX panorama_views_by_space ON panorama_views USING btree (tenant_id, space_id) WHERE (visibility = 'shared'::text);

CREATE INDEX panorama_workload_view_pins_by_view ON panorama_workload_view_pins USING btree (tenant_id, view_id);

CREATE INDEX project_configuration_audit_by_member ON audit_events USING btree (tenant_id, project_id, actor_member_id, occurred_at DESC, id DESC) WHERE ((actor_member_id IS NOT NULL) AND project_configuration_audit_allows(event_type, resource_type));

CREATE INDEX project_configuration_audit_by_type ON audit_events USING btree (tenant_id, project_id, event_type, occurred_at DESC, id DESC) WHERE project_configuration_audit_allows(event_type, resource_type);

CREATE INDEX project_configuration_audit_chronology ON audit_events USING btree (tenant_id, project_id, occurred_at DESC, id DESC) WHERE project_configuration_audit_allows(event_type, resource_type);

CREATE INDEX project_members_by_member ON project_members USING btree (tenant_id, member_id, project_id);

CREATE INDEX project_role_default_binding_members_member_idx ON project_role_default_binding_members USING btree (tenant_id, project_id, member_id);

CREATE INDEX project_template_lifecycle_audit_actor ON project_template_lifecycle_audit USING btree (tenant_id, actor_member_id, occurred_at);

CREATE INDEX project_templates_recycle_bin ON project_templates USING btree (tenant_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);

CREATE INDEX project_view_group_grants_by_group ON project_view_group_grants USING btree (tenant_id, group_id, project_id, view_id);

CREATE INDEX project_view_member_grants_by_member ON project_view_member_grants USING btree (tenant_id, project_id, member_id, view_id);

CREATE INDEX project_view_records_by_record ON project_view_records USING btree (tenant_id, project_id, record_id, view_id);

CREATE INDEX project_views_by_deletion ON project_views USING btree (tenant_id, project_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);

CREATE INDEX project_views_by_owner ON project_views USING btree (tenant_id, project_id, created_by_member_id) WHERE (visibility = 'private'::text);

CREATE INDEX project_views_shared ON project_views USING btree (tenant_id, project_id) WHERE (visibility = 'shared'::text);

CREATE INDEX projects_by_template_revision ON projects USING btree (tenant_id, template_id, template_revision) WHERE (template_id IS NOT NULL);

CREATE INDEX projects_recycle_bin ON projects USING btree (tenant_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);

CREATE INDEX record_assignees_by_member ON record_assignees USING btree (tenant_id, project_id, member_id, record_id);

CREATE INDEX record_assignees_my_work ON record_assignees USING btree (tenant_id, member_id, project_id, record_id);

CREATE INDEX record_comments_scope ON record_comments USING btree (tenant_id, project_id, record_id, created_at DESC, id DESC);

CREATE INDEX record_links_by_source_anchor ON record_links USING btree (tenant_id, project_id, source_id, relation_id COLLATE "C", target_id);

CREATE INDEX record_links_by_target_anchor ON record_links USING btree (tenant_id, project_id, target_id, relation_id COLLATE "C", source_id);

CREATE INDEX record_links_reverse ON record_links USING btree (tenant_id, project_id, relation_id, target_id, source_id);

CREATE UNIQUE INDEX record_links_hierarchy_single_parent ON record_links (tenant_id, project_id, target_id) WHERE hierarchy;

CREATE INDEX record_node_assignees_by_member ON record_node_assignees USING btree (tenant_id, member_id, project_id, record_id);

CREATE INDEX record_node_assignees_by_record ON record_node_assignees USING btree (tenant_id, project_id, record_id);

CREATE INDEX record_node_attempts_active ON record_node_attempts USING btree (tenant_id, project_id, record_id, "position") WHERE ((current_node_id IS NOT NULL) AND ((snapshot ->> 'state'::text) = 'active'::text));

CREATE INDEX record_node_attempts_automation_dwell ON record_node_attempts USING btree (tenant_id, project_id, dwell_opened_at, record_id, node_id, attempt) WHERE (dwell_opened_at IS NOT NULL);

CREATE INDEX record_node_attempts_by_position ON record_node_attempts USING btree (tenant_id, project_id, record_id, "position");

CREATE INDEX record_node_personal_plan_member_history ON record_node_personal_plan_revisions USING btree (tenant_id, project_id, record_id, flow_config_revision, flow_key, workflow_epoch, node_id, actor_member_id, revision DESC) WHERE (change_kind = 'schedule'::text);

CREATE INDEX record_node_task_bindings_by_owner ON record_node_task_bindings USING btree (tenant_id, project_id, owner_id, owner_flow_revision, owner_flow_key, owner_workflow_epoch, owner_node_id, task_id);

CREATE INDEX record_plan_activity_dependencies_by_predecessor ON record_plan_activity_dependencies USING btree (tenant_id, project_id, predecessor_record_id, predecessor_node_id);

CREATE INDEX record_plan_activity_dependencies_by_root ON record_plan_activity_dependencies USING btree (tenant_id, project_id, root_record_id);

CREATE INDEX record_plan_template_date_rules_by_source ON record_plan_template_date_rules USING btree (tenant_id, project_id, source_id);

CREATE INDEX record_plan_template_date_rules_by_target ON record_plan_template_date_rules USING btree (tenant_id, project_id, target_id);

CREATE INDEX record_role_assignments_by_member ON record_role_assignments USING btree (tenant_id, project_id, member_id, record_id);

CREATE INDEX record_role_assignments_member_work ON record_role_assignments USING btree (tenant_id, member_id, project_id, record_id);

CREATE INDEX records_automation_planned_due ON records USING btree (tenant_id, project_id, type_id, planned_due_date, id) WHERE ((archived_at IS NULL) AND (planned_due_date IS NOT NULL));

CREATE INDEX records_automation_status_dwell ON records USING btree (tenant_id, project_id, type_id, status, status_entered_at, id) WHERE ((archived_at IS NULL) AND (status_entered_at IS NOT NULL));

CREATE INDEX records_by_archive ON records USING btree (tenant_id, project_id, archived_at DESC, id DESC) WHERE (archived_at IS NOT NULL);

CREATE INDEX records_by_business_line ON records USING btree (tenant_id, project_id, business_line_id, created_at, id) WHERE (business_line_id IS NOT NULL);

CREATE INDEX records_by_deletion ON records USING btree (tenant_id, project_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);

CREATE INDEX records_by_type ON records USING btree (tenant_id, project_id, type_id, created_at, id) WHERE (archived_at IS NULL);

CREATE UNIQUE INDEX records_collection_position ON records USING btree (tenant_id, project_id, type_id, collection_position);

CREATE UNIQUE INDEX records_project_number_unique ON records USING btree (tenant_id, project_id, number_series_id, record_number) WHERE (number_series_id IS NOT NULL);

CREATE INDEX records_query_created ON records USING btree (tenant_id, project_id, created_at, id) WHERE (archived_at IS NULL);

CREATE INDEX records_query_title ON records USING btree (tenant_id, project_id, lower(title) COLLATE "C", id) WHERE (archived_at IS NULL);

CREATE INDEX space_access_requests_by_applicant ON space_access_requests USING btree (tenant_id, space_id, applicant_member_id, created_at DESC, id DESC);

CREATE INDEX space_access_requests_by_status ON space_access_requests USING btree (tenant_id, space_id, status, created_at DESC, id DESC);

CREATE INDEX space_access_requests_chronology ON space_access_requests USING btree (tenant_id, space_id, created_at DESC, id DESC);

CREATE UNIQUE INDEX space_access_requests_one_pending ON space_access_requests USING btree (tenant_id, space_id, applicant_member_id) WHERE (status = 'pending'::text);

CREATE INDEX space_department_grants_by_department ON space_department_grants USING btree (tenant_id, department_id, space_id);

CREATE INDEX space_members_by_member ON space_members USING btree (tenant_id, member_id, space_id);

CREATE UNIQUE INDEX space_permission_group_name_unique ON tenant_permission_groups USING btree (tenant_id, space_id, name) WHERE (space_id IS NOT NULL);

CREATE INDEX spaces_recycle_bin ON spaces USING btree (tenant_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);

CREATE INDEX task_dependencies_by_predecessor ON task_dependencies USING btree (tenant_id, project_id, predecessor_id, task_id);

CREATE INDEX tasks_by_owner ON tasks USING btree (tenant_id, project_id, owner_id, id);

CREATE INDEX tenant_department_ancestors_by_descendant ON tenant_department_ancestors USING btree (tenant_id, descendant_id, ancestor_id);

CREATE INDEX tenant_department_members_by_member ON tenant_department_members USING btree (tenant_id, member_id, department_id);

CREATE INDEX tenant_departments_active_by_name ON tenant_departments USING btree (tenant_id, name COLLATE "C", department_key COLLATE "C") WHERE active;

CREATE INDEX tenant_departments_by_parent ON tenant_departments USING btree (tenant_id, parent_id, id);

CREATE INDEX tenant_member_audit_events_actor ON tenant_member_audit_events USING btree (tenant_id, actor_member_id, occurred_at);

CREATE INDEX tenant_member_reporting_lines_by_manager ON tenant_member_reporting_lines USING btree (tenant_id, manager_id, member_id);

CREATE UNIQUE INDEX tenant_members_employee_no_unique ON tenant_members USING btree (tenant_id, employee_no) WHERE (employee_no IS NOT NULL);

CREATE INDEX tenant_permission_group_departments_department_idx ON tenant_permission_group_departments USING btree (tenant_id, department_id, group_id);

CREATE INDEX tenant_permission_group_members_member_idx ON tenant_permission_group_members USING btree (tenant_id, member_id, group_id);

CREATE UNIQUE INDEX tenant_permission_group_name_unique ON tenant_permission_groups USING btree (tenant_id, name) WHERE (space_id IS NULL);

CREATE INDEX tenant_planning_team_departments_by_department ON tenant_planning_team_departments USING btree (tenant_id, department_id, team_id);

CREATE INDEX tenant_planning_team_spaces_by_space ON tenant_planning_team_spaces USING btree (tenant_id, space_id, team_id);

CREATE INDEX work_time_entries_active_author_record ON work_time_entries USING btree (tenant_id, project_id, record_id, member_id, work_date DESC, id DESC) WHERE (voided_at IS NULL);

CREATE INDEX work_time_entries_active_member_date ON work_time_entries USING btree (tenant_id, member_id, work_date DESC, id DESC) WHERE (voided_at IS NULL);

CREATE INDEX work_time_entries_active_team_summary ON work_time_entries USING btree (tenant_id, project_id, record_id, node_id, workflow_config_revision, workflow_type_id, workflow_id, workflow_epoch, work_date) INCLUDE (member_id, minutes) WHERE (voided_at IS NULL);

CREATE INDEX work_time_entries_current_node_attempt ON work_time_entries USING btree (tenant_id, project_id, record_id, node_id, workflow_config_revision, workflow_type_id, workflow_id, workflow_epoch, node_attempt) WHERE ((voided_at IS NULL) AND (node_attempt IS NOT NULL));

CREATE INDEX project_workflow_upgrade_jobs_pending ON project_workflow_upgrade_jobs (available_at, created_at, tenant_id, project_id, definition_revision)
    WHERE state = 'pending';

CREATE UNIQUE INDEX work_item_type_reuses_unique_project_source ON work_item_type_reuses
    (tenant_id, target_project_id, source_project_id, source_type_id) WHERE state <> 'detached' AND source_project_id IS NOT NULL;

CREATE UNIQUE INDEX work_item_type_reuses_unique_template_source ON work_item_type_reuses
    (tenant_id, target_project_id, source_template_id, source_type_id) WHERE state <> 'detached' AND source_template_id IS NOT NULL;

CREATE INDEX work_item_type_reuses_due ON work_item_type_reuses (next_attempt_at, id)
    WHERE state IN ('active','blocked') AND next_attempt_at IS NOT NULL;

CREATE INDEX work_item_type_reuses_active_project_source ON work_item_type_reuses (tenant_id, source_project_id)
    WHERE state IN ('active','blocked') AND source_project_id IS NOT NULL;

CREATE INDEX work_item_type_reuses_active_template_source ON work_item_type_reuses (tenant_id, source_template_id)
    WHERE state IN ('active','blocked') AND source_template_id IS NOT NULL;

CREATE INDEX space_audit_by_member ON space_audit_events USING btree (tenant_id, space_id, actor_member_id, occurred_at DESC, id DESC) WHERE space_audit_actor_is_local(details);

CREATE INDEX space_audit_by_type ON space_audit_events USING btree (tenant_id, space_id, event_type, occurred_at DESC, id DESC);

CREATE INDEX space_audit_chronology ON space_audit_events USING btree (tenant_id, space_id, occurred_at DESC, id DESC);

CREATE INDEX space_event_outbox_by_space ON space_event_outbox USING btree (tenant_id, space_id, "position");

CREATE INDEX metric_boards_by_scope ON metric_boards (tenant_id, space_id, project_id);

CREATE INDEX metric_boards_active_by_space ON metric_boards (tenant_id, space_id, name COLLATE "C", id)
    WHERE project_id IS NULL AND deleted_at IS NULL;

CREATE INDEX metric_boards_active_by_project ON metric_boards (tenant_id, project_id, name COLLATE "C", id)
    WHERE project_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX metric_boards_deleted_by_scope ON metric_boards (tenant_id, space_id, project_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;

CREATE INDEX metric_board_member_grants_by_member ON metric_board_member_grants (tenant_id, member_id);

CREATE INDEX metric_board_member_grants_by_project_member ON metric_board_member_grants (tenant_id, project_id, member_id)
    WHERE project_id IS NOT NULL;

CREATE INDEX metric_board_group_grants_by_group ON metric_board_group_grants (tenant_id, group_id);

CREATE INDEX metric_chart_snapshot_streams_by_detail_chart ON metric_chart_snapshot_streams
    (tenant_id, anchor_project_id, anchor_type_id, detail_chart_id) WHERE detail_chart_id IS NOT NULL;

CREATE INDEX metric_chart_snapshot_streams_by_anchor ON metric_chart_snapshot_streams
    (tenant_id, anchor_project_id, anchor_type_id, anchor_record_id) WHERE anchor_record_id IS NOT NULL;

CREATE INDEX metric_chart_snapshots_by_capturer ON metric_chart_snapshots
    (tenant_id, captured_by_member_id) WHERE captured_by_member_id IS NOT NULL;

CREATE INDEX record_plan_baselines_by_record ON record_plan_baselines
    (tenant_id, project_id, record_id, created_at DESC, id DESC);

CREATE INDEX record_review_issues_source_attempt ON record_review_issues
    (tenant_id, project_id, source_record_id, source_node_id, source_node_attempt, raised_at DESC, issue_record_id DESC);

CREATE INDEX record_review_issues_gate ON record_review_issues
    (tenant_id, project_id, source_record_id, gate_workflow_epoch, gate_node_id, gate_from_attempt);

CREATE INDEX member_review_issue_notifications_issue ON member_review_issue_notifications
    (tenant_id, project_id, issue_record_id);

CREATE INDEX search_documents_content_trgm ON search_documents USING gin (content extensions.gin_trgm_ops);

CREATE INDEX search_documents_pinyin_trgm ON search_documents USING gin (pinyin extensions.gin_trgm_ops)
    WHERE fragment_kind = 'title';

CREATE INDEX search_documents_initials_trgm ON search_documents USING gin (initials extensions.gin_trgm_ops)
    WHERE fragment_kind = 'title';

CREATE INDEX search_documents_title_prefix ON search_documents
    (tenant_id, project_id, object_kind, left(content, 2) text_pattern_ops)
    WHERE fragment_kind = 'title';

CREATE INDEX search_documents_work_item_scope ON search_documents
    (tenant_id, project_id, fragment_kind)
    WHERE object_kind = 'work_item';

CREATE INDEX search_documents_catalog_scope ON search_documents
    (tenant_id, object_kind, project_id) WHERE object_kind <> 'work_item';

CREATE INDEX search_recent_items_by_access ON search_recent_items
    (tenant_id, member_id, accessed_at DESC);

CREATE INDEX record_import_sessions_by_project ON record_import_sessions
    (tenant_id, project_id, created_at DESC, id DESC);

CREATE INDEX record_import_sessions_queue ON record_import_sessions
    (available_at, created_at, id)
    WHERE queued_at IS NOT NULL AND status IN ('pending', 'running');

CREATE INDEX record_import_sessions_running_project ON record_import_sessions
    (tenant_id, project_id)
    WHERE status = 'running';

CREATE INDEX record_import_sessions_running_tenant ON record_import_sessions
    (tenant_id)
    WHERE status = 'running';

CREATE INDEX record_import_sessions_expires ON record_import_sessions
    (expires_at);

CREATE INDEX record_import_sessions_incomplete_project
    ON record_import_sessions (tenant_id, project_id) WHERE status IN ('pending','running');

CREATE INDEX record_import_sessions_incomplete_installation
    ON record_import_sessions (tenant_id, actor_installation_id)
    WHERE status IN ('pending','running') AND actor_installation_id IS NOT NULL;

CREATE INDEX record_import_rows_pending ON record_import_rows
    (tenant_id, project_id, import_id, row_index)
    WHERE execution_status = 'pending';

CREATE INDEX record_import_rows_errors ON record_import_rows
    (tenant_id, project_id, import_id, row_index)
    WHERE execution_status IN ('failed', 'skipped') OR preview_valid = false;

CREATE INDEX member_record_import_notifications_import ON member_record_import_notifications
    (tenant_id, project_id, import_id);

CREATE INDEX record_node_intents_due ON record_node_intents
    (next_attempt_at, tenant_id, project_id, id) WHERE state = 'pending';

CREATE INDEX record_node_intent_items_attempt ON record_node_intent_items
    (tenant_id, project_id, record_id, node_id, attempt, intent_id);

CREATE INDEX background_job_leases_tenant ON background_job_leases (tenant_id);

CREATE INDEX background_job_leases_expiry ON background_job_leases (leased_until)
    WHERE leased_until IS NOT NULL;

CREATE INDEX job_delivery_scopes_tenant ON job_delivery_scopes (tenant_id);

CREATE INDEX tenant_owners ON tenant_admins(tenant_id, member_id) WHERE role = 'owner';

CREATE INDEX account_credential_audit_by_user ON account_credential_audit_events(user_id, occurred_at);

CREATE INDEX account_contacts_by_user ON account_contacts(user_id);

CREATE UNIQUE INDEX account_setups_open ON account_setups(user_id) WHERE consumed_at IS NULL AND revoked_at IS NULL;

CREATE INDEX account_setups_expiry ON account_setups(expires_at);

CREATE INDEX account_sessions_active ON account_sessions(user_id) WHERE revoked_at IS NULL;

CREATE INDEX account_sessions_expiry ON account_sessions(expires_at);

CREATE INDEX member_sessions_by_account ON member_sessions(account_session_digest)
    WHERE account_session_digest IS NOT NULL AND revoked_at IS NULL;

CREATE INDEX sign_in_transactions_expiry ON sign_in_transactions(expires_at);

CREATE INDEX sign_in_tickets_expiry ON sign_in_tickets(expires_at);

CREATE INDEX sign_in_tickets_by_account ON sign_in_tickets(account_session_digest);

CREATE INDEX file_uploads_pending ON file_uploads(state,expires_at,id)
  WHERE state NOT IN ('committed','discarded');

CREATE INDEX file_uploads_gc ON file_uploads(delete_after,id) WHERE state='discarding';

CREATE INDEX file_uploads_ready ON file_uploads(job_ready_at,id)
  WHERE state IN ('opening','sealing','verifying','discarding') AND job_ready_at IS NOT NULL;

CREATE INDEX media_runs_pending ON media_runs(job_ready_at,created_at,id) WHERE state='queued';

CREATE INDEX media_staging_due ON media_staging(cleanup_after);

CREATE INDEX record_files_by_field ON record_file_bindings(tenant_id,project_id,record_id,field_id);

CREATE INDEX agent_runs_by_record ON agent_runs(tenant_id, project_id, record_id, id);

CREATE INDEX agent_runs_active_source ON agent_runs(tenant_id, project_id, record_id, agent_id, comment_id)
    WHERE ended_at IS NULL;

CREATE INDEX agent_runs_ready ON agent_runs(tenant_id, runtime_id, ready_at, id) WHERE status = 'queued';

CREATE INDEX agent_runs_busy ON agent_runs(tenant_id, agent_id) WHERE status IN ('claimed','running');

CREATE UNIQUE INDEX agent_one_lease ON agent_attempts(tenant_id, project_id, run_id)
    WHERE released_at IS NULL;

CREATE INDEX agent_orphans ON agent_attempts(tenant_id, runtime_id, released_at)
    WHERE released_at IS NOT NULL AND started_at IS NOT NULL AND stopped_at IS NULL;

CREATE UNIQUE INDEX agent_one_question ON agent_questions(tenant_id, project_id, run_id)
    WHERE answer_seq IS NULL;

CREATE INDEX record_exports_member_idx ON record_exports (tenant_id, project_id, member_id, created_at DESC, id DESC);

CREATE INDEX record_exports_queue_idx ON record_exports (created_at, id) WHERE status IN ('queued', 'running');

CREATE INDEX record_exports_cleanup_idx ON record_exports (cleanup_at);

CREATE INDEX record_batches_member_idx ON record_batches (tenant_id, project_id, member_id, created_at DESC, id DESC);

CREATE INDEX record_batches_queue_idx ON record_batches (queued_at, id) WHERE status IN ('queued', 'running');

CREATE INDEX record_batches_expiry_idx ON record_batches (expires_at);

CREATE UNIQUE INDEX spaces_creation_idempotency_idx
    ON spaces (tenant_id, creation_idempotency_member_id, creation_idempotency_key)
    WHERE creation_idempotency_key IS NOT NULL;

CREATE INDEX member_personal_notifications_event_recipient_idx
    ON member_personal_notifications (tenant_id, project_id, event_id, recipient_member_id)
    WHERE event_id IS NOT NULL;

CREATE UNIQUE INDEX member_sessions_id_idx ON member_sessions (tenant_id, id);

CREATE INDEX external_identities_by_member ON external_identities (tenant_id, member_id);

CREATE INDEX connection_sign_ins_expiry ON connection_sign_ins (expires_at);

CREATE INDEX identity_audit_events_by_tenant ON identity_audit_events (tenant_id, id);

CREATE INDEX identity_audit_events_by_connection ON identity_audit_events (connection_id, id) WHERE connection_id IS NOT NULL;

CREATE INDEX member_sessions_by_connection ON member_sessions (connection_id)
    WHERE connection_id IS NOT NULL AND revoked_at IS NULL;

CREATE INDEX verification_challenges_target_idx ON verification_challenges (kind, target, created_at DESC);

CREATE INDEX verification_challenges_expiry_idx ON verification_challenges (expires_at);

CREATE INDEX identity_messages_due_idx ON identity_messages (next_attempt_at, id);

CREATE INDEX identity_messages_expiry_idx ON identity_messages (expires_at);

CREATE UNIQUE INDEX tenant_invitations_open_target_unique
    ON tenant_invitations (tenant_id, target)
    WHERE accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL;

CREATE INDEX tenant_invitations_by_tenant_created
    ON tenant_invitations (tenant_id, created_at DESC, id DESC);

CREATE INDEX tenant_invitations_open_by_target
    ON tenant_invitations (target, expires_at)
    WHERE accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL;

CREATE INDEX tenant_invitations_expiry_idx
    ON tenant_invitations (expires_at);

CREATE INDEX invitation_role_jobs_pending
    ON invitation_role_jobs (created_at, tenant_id, invitation_id)
    WHERE applied_at IS NULL;

CREATE INDEX identity_audit_events_invitation_mails
    ON identity_audit_events (tenant_id, occurred_at)
    WHERE action IN ('invitation_created', 'invitation_resent');

CREATE UNIQUE INDEX metric_work_item_status_spans_revision_idx
    ON metric_work_item_status_spans (tenant_id, project_id, record_id, entered_revision);

CREATE UNIQUE INDEX metric_work_item_status_spans_open_idx
    ON metric_work_item_status_spans (tenant_id, project_id, record_id)
    WHERE exited_at IS NULL;

CREATE INDEX metric_work_item_status_spans_window_idx
    ON metric_work_item_status_spans (tenant_id, project_id, entered_at, exited_at);

CREATE INDEX tenants_by_creator ON tenants (created_by_user_id)
    WHERE created_by_user_id IS NOT NULL;

CREATE UNIQUE INDEX tenant_domains_verified_unique
    ON tenant_domains (domain)
    WHERE verified_at IS NOT NULL;

CREATE INDEX member_notification_preferences_email_instant_idx
    ON member_notification_preferences (tenant_id, member_id)
    WHERE email_mode = 'instant';

CREATE INDEX member_notification_preferences_email_daily_due_idx
    ON member_notification_preferences (email_daily_next_at, tenant_id, member_id)
    WHERE email_mode = 'daily' AND email_daily_next_at IS NOT NULL;

CREATE INDEX member_notification_preferences_email_daily_leased_idx
    ON member_notification_preferences (tenant_id, member_id, email_daily_lease_expires_at)
    WHERE email_daily_lease_token IS NOT NULL;

CREATE INDEX member_notification_preferences_email_daily_recent_idx
    ON member_notification_preferences (tenant_id, email_daily_last_attempt_at DESC)
    WHERE email_daily_last_attempt_at IS NOT NULL;

CREATE INDEX member_notification_mail_deliveries_retry_idx
    ON member_notification_mail_deliveries (next_attempt_at, tenant_id, notification_id)
    WHERE status = 'retrying';

CREATE INDEX member_notification_mail_deliveries_leased_idx
    ON member_notification_mail_deliveries (tenant_id, recipient_member_id, lease_expires_at)
    WHERE status = 'leased';

CREATE INDEX member_notification_mail_deliveries_tenant_recent_idx
    ON member_notification_mail_deliveries (tenant_id, last_attempt_at DESC);

CREATE UNIQUE INDEX sprint_scope_entries_open_stay_idx
    ON sprint_scope_entries (tenant_id, project_id, sprint_id, record_id)
    WHERE removed_at IS NULL;

CREATE INDEX sprint_scope_entries_open_record_idx
    ON sprint_scope_entries (tenant_id, project_id, record_id)
    WHERE removed_at IS NULL;

CREATE INDEX audit_events_work_item_history_by_project
    ON audit_events USING btree (tenant_id, project_id, occurred_at, id);

CREATE UNIQUE INDEX record_presets_name_idx
    ON record_presets (tenant_id, project_id, type_id, lower(name));

CREATE INDEX record_presets_list_idx
    ON record_presets (tenant_id, project_id, lower(name) COLLATE "C", id);

CREATE INDEX record_comments_replies_idx
    ON record_comments (tenant_id, project_id, record_id, parent_comment_id, created_at, id)
    WHERE parent_comment_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX record_comment_reactions_member_idx ON record_comment_reactions (tenant_id, project_id, member_id);

CREATE INDEX record_comment_files_orphans_idx ON record_comment_files (tenant_id, project_id, file_id)
    WHERE comment_id IS NULL;

CREATE UNIQUE INDEX member_follower_notifications_comment_recipient
    ON member_follower_notifications (tenant_id, project_id, record_id, comment_id, recipient_member_id)
    WHERE comment_id IS NOT NULL;

CREATE UNIQUE INDEX project_access_requests_pending_idx
    ON project_access_requests (tenant_id, project_id, applicant_member_id) WHERE status = 'pending';

CREATE INDEX project_access_requests_review_idx
    ON project_access_requests (tenant_id, project_id, status, created_at DESC, id DESC);

CREATE INDEX project_access_requests_mine_idx
    ON project_access_requests (tenant_id, project_id, applicant_member_id, created_at DESC, id DESC);

CREATE INDEX project_access_requests_mine_status_idx
    ON project_access_requests (tenant_id, project_id, applicant_member_id, status, created_at DESC, id DESC);

CREATE INDEX member_project_access_notifications_pending_idx
    ON member_project_access_notifications (tenant_id, project_id) WHERE status = 'pending';

CREATE INDEX message_relay_queue_due ON message_relay_queue (available_at)
    WHERE published_at IS NULL AND blocked_at IS NULL;

CREATE INDEX message_relay_queue_head ON message_relay_queue
    (tenant_id, source, destination, partition_key, stream_sequence) WHERE published_at IS NULL;

CREATE INDEX message_quarantine_paused ON message_quarantine (failed_at) WHERE paused;

CREATE TRIGGER task_dependencies_mutation_stamp BEFORE UPDATE ON task_dependencies FOR EACH ROW EXECUTE FUNCTION rotate_plan_edge_mutation_stamp();

CREATE TRIGGER record_plan_activity_dependencies_mutation_stamp BEFORE UPDATE ON record_plan_activity_dependencies FOR EACH ROW EXECUTE FUNCTION rotate_plan_edge_mutation_stamp();

CREATE TRIGGER cross_project_plan_dependencies_mutation_stamp BEFORE UPDATE ON cross_project_plan_dependencies FOR EACH ROW EXECUTE FUNCTION rotate_plan_edge_mutation_stamp();

CREATE TRIGGER cross_project_plan_date_rules_mutation_stamp BEFORE UPDATE ON cross_project_plan_date_rules FOR EACH ROW EXECUTE FUNCTION rotate_plan_edge_mutation_stamp();

CREATE TRIGGER cross_space_link_project_endpoints BEFORE INSERT OR UPDATE OF tenant_id, relation_id, source_project_id, target_project_id, source_record_id, target_record_id ON cross_space_record_links FOR EACH ROW EXECUTE FUNCTION check_cross_space_link_project_endpoints();

CREATE TRIGGER metric_charts_touch_updated_at BEFORE UPDATE OF revision ON metric_charts FOR EACH ROW WHEN ((old.revision IS DISTINCT FROM new.revision)) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER panorama_views_preserve_scope BEFORE UPDATE OF settings ON panorama_views FOR EACH ROW EXECUTE FUNCTION preserve_panorama_view_scope();

CREATE TRIGGER panorama_views_touch_updated_at BEFORE UPDATE OF revision ON panorama_views FOR EACH ROW WHEN ((old.revision IS DISTINCT FROM new.revision)) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER project_record_number_series_immutable_identity BEFORE UPDATE OF tenant_id, project_id, id, prefix ON project_record_number_series FOR EACH ROW WHEN (((old.tenant_id IS DISTINCT FROM new.tenant_id) OR (old.project_id IS DISTINCT FROM new.project_id) OR (old.id IS DISTINCT FROM new.id) OR (old.prefix IS DISTINCT FROM new.prefix))) EXECUTE FUNCTION reject_record_number_series_identity_change();

CREATE TRIGGER project_template_drafts_touch_updated_at BEFORE UPDATE OF draft_revision ON project_template_drafts FOR EACH ROW WHEN ((old.draft_revision IS DISTINCT FROM new.draft_revision)) EXECUTE FUNCTION set_project_template_draft_updated_at();

CREATE TRIGGER project_templates_touch_updated_at BEFORE UPDATE OF current_revision ON project_templates FOR EACH ROW WHEN ((old.current_revision IS DISTINCT FROM new.current_revision)) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER project_views_preserve_scope BEFORE UPDATE OF settings ON project_views FOR EACH ROW EXECUTE FUNCTION preserve_project_view_scope();

CREATE TRIGGER project_views_touch_updated_at BEFORE UPDATE OF revision ON project_views FOR EACH ROW WHEN ((old.revision IS DISTINCT FROM new.revision)) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER projects_touch_updated_at BEFORE UPDATE OF name, space_id, current_config_revision, template_id, template_revision ON projects FOR EACH ROW WHEN (((old.name IS DISTINCT FROM new.name) OR (old.space_id IS DISTINCT FROM new.space_id) OR (old.current_config_revision IS DISTINCT FROM new.current_config_revision) OR (old.template_id IS DISTINCT FROM new.template_id) OR (old.template_revision IS DISTINCT FROM new.template_revision))) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER records_immutable_collection_position BEFORE UPDATE OF collection_position ON records FOR EACH ROW WHEN ((old.collection_position IS DISTINCT FROM new.collection_position)) EXECUTE FUNCTION reject_record_collection_position_change();

CREATE TRIGGER record_assignees_sync_assignment_clock AFTER INSERT OR DELETE ON record_assignees
    FOR EACH ROW EXECUTE FUNCTION sync_record_assignment_clock();

CREATE TRIGGER record_role_assignments_sync_assignment_clock AFTER INSERT OR DELETE ON record_role_assignments
    FOR EACH ROW EXECUTE FUNCTION sync_record_assignment_clock();

CREATE TRIGGER records_sync_field_clocks AFTER INSERT OR UPDATE OF attributes ON records
    FOR EACH ROW EXECUTE FUNCTION sync_record_field_clocks();

CREATE TRIGGER record_node_attempts_advance_stamps BEFORE UPDATE OF snapshot ON record_node_attempts
    FOR EACH ROW WHEN (OLD.snapshot IS DISTINCT FROM NEW.snapshot) EXECUTE FUNCTION advance_record_node_attempt_stamps();

CREATE TRIGGER record_node_assignees_advance_stamp AFTER INSERT OR DELETE ON record_node_assignees
    FOR EACH ROW EXECUTE FUNCTION advance_record_node_roster_stamp();

CREATE TRIGGER records_advance_node_lifecycle_stamp
    BEFORE UPDATE OF archived_at, deleted_at, terminated_at, frozen_at ON records
    FOR EACH ROW WHEN (
        OLD.archived_at IS DISTINCT FROM NEW.archived_at
        OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at
        OR OLD.terminated_at IS DISTINCT FROM NEW.terminated_at
        OR OLD.frozen_at IS DISTINCT FROM NEW.frozen_at
    ) EXECUTE FUNCTION advance_record_node_lifecycle_stamp();

CREATE TRIGGER records_touch_header_clock
    BEFORE UPDATE OF title, type_id, status, flow_key, archived_at, deleted_at,
        terminated_at, terminated_by_member_id, termination_reason_id, termination_note,
        frozen_at, frozen_by_member_id, freeze_note,
        business_line_id, business_line_space_id, planned_start_date, planned_due_date,
        estimate_minutes, number_series_id, record_number ON records
    FOR EACH ROW WHEN (
        ROW(OLD.title, OLD.type_id, OLD.status, OLD.flow_key, OLD.archived_at, OLD.deleted_at,
            OLD.terminated_at, OLD.terminated_by_member_id, OLD.termination_reason_id, OLD.termination_note,
            OLD.frozen_at, OLD.frozen_by_member_id, OLD.freeze_note,
            OLD.business_line_id, OLD.business_line_space_id, OLD.planned_start_date, OLD.planned_due_date,
            OLD.estimate_minutes, OLD.number_series_id, OLD.record_number)
        IS DISTINCT FROM
        ROW(NEW.title, NEW.type_id, NEW.status, NEW.flow_key, NEW.archived_at, NEW.deleted_at,
            NEW.terminated_at, NEW.terminated_by_member_id, NEW.termination_reason_id, NEW.termination_note,
            NEW.frozen_at, NEW.frozen_by_member_id, NEW.freeze_note,
            NEW.business_line_id, NEW.business_line_space_id, NEW.planned_start_date, NEW.planned_due_date,
            NEW.estimate_minutes, NEW.number_series_id, NEW.record_number)
    ) EXECUTE FUNCTION touch_record_header_clock();

CREATE TRIGGER records_touch_updated_at BEFORE UPDATE OF revision ON records FOR EACH ROW WHEN ((old.revision IS DISTINCT FROM new.revision)) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER space_business_lines_touch_updated_at BEFORE UPDATE OF name, parent_id, sort_position, active, routing_key ON space_business_lines FOR EACH ROW WHEN (((old.name IS DISTINCT FROM new.name) OR (old.parent_id IS DISTINCT FROM new.parent_id) OR (old.sort_position IS DISTINCT FROM new.sort_position) OR (old.active IS DISTINCT FROM new.active) OR (old.routing_key IS DISTINCT FROM new.routing_key))) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER spaces_touch_updated_at BEFORE UPDATE OF name, icon_key, base_time_zone, show_late_nodes, settings_revision ON spaces FOR EACH ROW WHEN (((old.name IS DISTINCT FROM new.name) OR (old.icon_key IS DISTINCT FROM new.icon_key) OR (old.base_time_zone IS DISTINCT FROM new.base_time_zone) OR (old.show_late_nodes IS DISTINCT FROM new.show_late_nodes) OR (old.settings_revision IS DISTINCT FROM new.settings_revision))) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER tenant_departments_touch_updated_at BEFORE UPDATE OF name, department_key, parent_id, active ON tenant_departments FOR EACH ROW WHEN (((old.name IS DISTINCT FROM new.name) OR (old.department_key IS DISTINCT FROM new.department_key) OR (old.parent_id IS DISTINCT FROM new.parent_id) OR (old.active IS DISTINCT FROM new.active))) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER tenant_members_touch_updated_at BEFORE INSERT OR UPDATE OF name, employee_no, job_title, employment_type, work_email, work_phone, disabled_at, left_at ON tenant_members FOR EACH ROW EXECUTE FUNCTION set_tenant_member_updated_at();

CREATE TRIGGER tenant_permission_groups_touch_updated_at BEFORE UPDATE OF name, revision, active, space_id ON tenant_permission_groups FOR EACH ROW WHEN (((old.name IS DISTINCT FROM new.name) OR (old.revision IS DISTINCT FROM new.revision) OR (old.active IS DISTINCT FROM new.active) OR (old.space_id IS DISTINCT FROM new.space_id))) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER tenants_update_profile_timestamp BEFORE UPDATE OF name, slug ON tenants FOR EACH ROW WHEN (((old.name IS DISTINCT FROM new.name) OR (old.slug IS DISTINCT FROM new.slug))) EXECUTE FUNCTION set_tenant_profile_updated_at();

CREATE TRIGGER users_revoke_credentials_on_disable AFTER UPDATE OF status ON users FOR EACH ROW WHEN ((old.status IS DISTINCT FROM new.status) AND (new.status <> 'active')) EXECUTE FUNCTION revoke_credentials_for_disabled_account();

CREATE TRIGGER users_audit_lifecycle AFTER INSERT OR UPDATE OF status ON users FOR EACH ROW EXECUTE FUNCTION audit_user_account_lifecycle();

CREATE TRIGGER users_update_profile_timestamp BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION set_user_profile_updated_at();

CREATE TRIGGER metric_boards_touch_updated_at BEFORE UPDATE OF revision ON metric_boards
    FOR EACH ROW WHEN (old.revision IS DISTINCT FROM new.revision) EXECUTE FUNCTION set_core_entity_updated_at();

CREATE TRIGGER users_rotate_node_intent_grant BEFORE UPDATE OF status ON users
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION rotate_node_intent_grant_stamp();

CREATE TRIGGER tenant_members_rotate_node_intent_grant BEFORE UPDATE OF disabled_at, left_at, user_id ON tenant_members
    FOR EACH ROW WHEN ((OLD.disabled_at, OLD.left_at, OLD.user_id) IS DISTINCT FROM (NEW.disabled_at, NEW.left_at, NEW.user_id))
    EXECUTE FUNCTION rotate_node_intent_grant_stamp();

CREATE TRIGGER project_members_rotate_node_intent_grant BEFORE UPDATE OF role ON project_members
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role) EXECUTE FUNCTION rotate_node_intent_grant_stamp();

CREATE TRIGGER space_members_rotate_node_intent_grant BEFORE UPDATE OF role ON space_members
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role) EXECUTE FUNCTION rotate_node_intent_grant_stamp();

CREATE TRIGGER records_rotate_node_intent_grant BEFORE UPDATE OF business_line_id, business_line_space_id, created_by_member_id ON records
    FOR EACH ROW WHEN ((OLD.business_line_id, OLD.business_line_space_id, OLD.created_by_member_id)
        IS DISTINCT FROM (NEW.business_line_id, NEW.business_line_space_id, NEW.created_by_member_id))
    EXECUTE FUNCTION rotate_node_intent_grant_stamp();

CREATE TRIGGER account_owner_immutable BEFORE UPDATE OF managed_by_tenant_id ON users
    FOR EACH ROW EXECUTE FUNCTION enforce_immutable_account_owner();

CREATE TRIGGER membership_scope BEFORE INSERT OR UPDATE OF tenant_id, user_id ON tenant_members
    FOR EACH ROW EXECUTE FUNCTION enforce_member_account_scope();

CREATE TRIGGER setup_scope BEFORE INSERT OR UPDATE OF tenant_id, user_id ON account_setups
    FOR EACH ROW EXECUTE FUNCTION enforce_account_setup_scope();

CREATE TRIGGER account_contact_scope BEFORE INSERT OR UPDATE OF user_id ON account_contacts
    FOR EACH ROW EXECUTE FUNCTION require_personal_account();

CREATE TRIGGER platform_admin_scope BEFORE INSERT OR UPDATE OF user_id ON platform_admins
    FOR EACH ROW EXECUTE FUNCTION require_personal_account();

CREATE TRIGGER account_session_scope BEFORE INSERT OR UPDATE OF user_id ON account_sessions
    FOR EACH ROW EXECUTE FUNCTION require_personal_account();

CREATE TABLE runtime_grant_checksums (
    role_name text PRIMARY KEY,
    checksum text NOT NULL CHECK (checksum ~ '^[0-9a-f]{64}$')
);
REVOKE ALL ON runtime_grant_checksums FROM PUBLIC;
