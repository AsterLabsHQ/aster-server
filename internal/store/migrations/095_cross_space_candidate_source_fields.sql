-- NULL means that the condition is no longer valid in the adopted definition.
-- A false result means that a valid condition did not match the record value.
CREATE FUNCTION cross_space_candidate_field_condition_result(
    condition jsonb, record_tenant text, record_project text, record_type text, record_values jsonb
) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE AS $$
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
      AND cardinality(def.read_role_ids) = 0 AND cardinality(def.read_group_ids) = 0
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

CREATE OR REPLACE FUNCTION cross_space_candidate_scope_allows(
    scope jsonb, source_line text, target_status text, target_title text,
    target_tenant text, target_project text, target_type text, target_values jsonb
) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE AS $$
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

CREATE FUNCTION cross_space_candidate_scope_allows(
    scope jsonb, source_line text, target_status text, target_title text,
    tenant text, target_project text, target_type text, target_values jsonb,
    source_project text, source_type text, source_values jsonb
) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE AS $$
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
