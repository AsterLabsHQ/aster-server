ALTER TABLE entity_types ADD COLUMN action_policy jsonb
    CHECK (action_policy IS NULL OR jsonb_typeof(action_policy) = 'object');
