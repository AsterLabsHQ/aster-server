ALTER TABLE record_plan_revisions
    ADD COLUMN date_rules jsonb CHECK (
        date_rules IS NULL OR (jsonb_typeof(date_rules) = 'array' AND jsonb_array_length(date_rules) <= 250)
    );
