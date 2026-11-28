ALTER TABLE entity_types
    ADD COLUMN overall_schedule jsonb,
    ADD CONSTRAINT entity_types_overall_schedule_check CHECK (
        CASE
            WHEN overall_schedule IS NULL THEN true
            WHEN NOT is_task AND jsonb_typeof(overall_schedule) = 'object'
                AND jsonb_typeof(overall_schedule->'roleIds') = 'array'
            THEN overall_schedule ?& ARRAY['dateRangeFieldId', 'estimateFieldId', 'roleIds']
                AND (overall_schedule - ARRAY['dateRangeFieldId', 'estimateFieldId', 'roleIds']) = '{}'::jsonb
                AND jsonb_typeof(overall_schedule->'dateRangeFieldId') = 'string'
                AND (overall_schedule->>'dateRangeFieldId') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
                AND jsonb_typeof(overall_schedule->'estimateFieldId') = 'string'
                AND (overall_schedule->>'estimateFieldId') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
                AND overall_schedule->>'dateRangeFieldId' <> overall_schedule->>'estimateFieldId'
                AND jsonb_array_length(overall_schedule->'roleIds') BETWEEN 1 AND 80
                AND jsonb_path_query_array(overall_schedule->'roleIds',
                    'strict $[*] ? (@.type() == "string" && @ like_regex "^[A-Za-z0-9_.-]{1,128}$")') = (overall_schedule->'roleIds')
            ELSE false
        END
    );
