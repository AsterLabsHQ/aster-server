ALTER TABLE tasks
    ADD COLUMN base_duration_workdays integer CHECK (base_duration_workdays BETWEEN 1 AND 366);

-- Applications retain the original child receipts in template item order.
-- Read the same immutable configuration revision that created those children.
WITH applications AS (
    SELECT applied.tenant_id, applied.project_id, applied.parent_id, applied.config_revision,
        CASE WHEN jsonb_typeof(applied.response->'items') = 'array'
            THEN applied.response->'items' ELSE '[]'::jsonb END AS children,
        CASE WHEN jsonb_typeof(template.value->'items') = 'array'
            THEN template.value->'items' ELSE '[]'::jsonb END AS definitions
    FROM task_template_applications applied
    JOIN project_config_revisions config
        ON (config.tenant_id, config.project_id, config.revision) =
           (applied.tenant_id, applied.project_id, applied.config_revision)
    CROSS JOIN LATERAL jsonb_array_elements(
        CASE WHEN jsonb_typeof(config.snapshot->'taskTemplates') = 'array'
            THEN config.snapshot->'taskTemplates' ELSE '[]'::jsonb END
    ) AS template(value)
    WHERE template.value->>'id' = applied.template_id
),
matched AS (
    SELECT work.tenant_id, work.project_id, work.id,
        CASE WHEN jsonb_typeof(definition.value->'durationWorkdays') = 'number'
            THEN (definition.value->>'durationWorkdays')::numeric END AS duration
    FROM applications applied
    CROSS JOIN LATERAL jsonb_array_elements(applied.children) WITH ORDINALITY AS child(value, position)
    JOIN LATERAL jsonb_array_elements(applied.definitions)
        WITH ORDINALITY AS definition(value, position) ON definition.position = child.position
    JOIN records work ON (work.tenant_id, work.project_id, work.id) =
        (applied.tenant_id, applied.project_id, child.value->>'id')
        AND work.config_revision = applied.config_revision
        AND work.type_id = child.value->>'typeId'
    WHERE child.value->>'ownerId' = applied.parent_id
        AND child.value->>'typeId' = definition.value->>'typeId'
        AND child.value->>'title' = definition.value->>'title'
        AND jsonb_array_length(applied.children) = jsonb_array_length(applied.definitions)
),
baseline AS (
    SELECT tenant_id, project_id, id, min(duration) AS duration
    FROM matched
    GROUP BY tenant_id, project_id, id
    HAVING count(*) = 1
)
UPDATE tasks task SET base_duration_workdays = baseline.duration::integer
FROM baseline
WHERE (task.tenant_id, task.project_id, task.id) = (baseline.tenant_id, baseline.project_id, baseline.id)
    AND baseline.duration BETWEEN 1 AND 366 AND baseline.duration = trunc(baseline.duration);
