CREATE FUNCTION cross_space_candidate_scope_allows(
    scope jsonb, source_line text, target_status text, target_title text,
    target_tenant text, target_project text, target_type text, target_values jsonb
) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT cross_space_candidate_scope_allows(scope, source_line, target_status, target_title)
       AND NOT EXISTS (
           SELECT 1
           FROM (
               SELECT scope AS clause WHERE scope IS NOT NULL
               UNION ALL
               SELECT rule AS clause
               FROM jsonb_array_elements(COALESCE(scope->'byBusinessLine', '[]'::jsonb)) AS rules(rule)
               WHERE rule->>'businessLineId' = source_line
           ) AS applicable
           CROSS JOIN LATERAL jsonb_array_elements(COALESCE(applicable.clause->'fieldConditions', '[]'::jsonb)) AS conditions(condition)
           WHERE NOT COALESCE((
               SELECT CASE
                   WHEN def.kind = 'text' AND jsonb_typeof(target_values->def.id) = 'string' THEN
                       CASE condition->>'operator'
                           WHEN 'eq' THEN (target_values->>def.id) = (condition->>'value')
                           WHEN 'contains' THEN strpos(lower(target_values->>def.id), lower(condition->>'value')) > 0
                           ELSE false
                       END
                   WHEN def.kind = 'select' AND condition->>'operator' = 'eq'
                       AND jsonb_typeof(target_values->def.id) = 'string'
                       THEN (target_values->>def.id) = (condition->>'value')
                   WHEN def.kind = 'multi_select' AND condition->>'operator' = 'contains'
                       AND jsonb_typeof(target_values->def.id) = 'array'
                       THEN (target_values->def.id) ? (condition->>'value')
                   ELSE false
               END
               FROM field_defs def
               WHERE (def.tenant_id, def.project_id, def.type_id, def.id) =
                   (target_tenant, target_project, target_type, condition->>'fieldId')
                 AND def.kind = (condition->>'kind')
                 AND cardinality(def.read_role_ids) = 0 AND cardinality(def.read_group_ids) = 0
                 AND (def.kind NOT IN ('select', 'multi_select') OR EXISTS (
                     SELECT 1 FROM field_options opt
                     WHERE (opt.tenant_id, opt.project_id, opt.type_id, opt.field_id, opt.id) =
                         (def.tenant_id, def.project_id, def.type_id, def.id, condition->>'value')
                 ))
           ), false)
       )
$$;
