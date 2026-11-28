ALTER TABLE module_defs
    ADD COLUMN visible_group_ids text[] NOT NULL DEFAULT '{}'::text[]
    CHECK (cardinality(visible_group_ids) <= 80);
