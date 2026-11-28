ALTER TABLE project_cross_space_field_bindings
    ADD COLUMN candidate_scope jsonb CHECK (jsonb_typeof(candidate_scope) = 'object');

CREATE FUNCTION cross_space_candidate_scope_allows(
    scope jsonb, source_line text, target_status text, target_title text
) RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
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
