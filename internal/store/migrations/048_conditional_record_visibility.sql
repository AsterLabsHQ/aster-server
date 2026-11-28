ALTER TABLE entity_types
    ADD COLUMN visibility_rules jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD CONSTRAINT entity_type_visibility_rules_shape CHECK (jsonb_typeof(visibility_rules) = 'array');
