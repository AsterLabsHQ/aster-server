ALTER TABLE field_defs DROP CONSTRAINT field_defs_kind_check;
ALTER TABLE field_defs
    ADD COLUMN formula jsonb,
    ADD CONSTRAINT field_defs_kind_check CHECK (kind IN ('text', 'number', 'select', 'boolean',
        'multi_select', 'date', 'date_range', 'percentage', 'url', 'member', 'multi_member',
        'rich_text', 'tags', 'attachment', 'compound', 'formula')),
    ADD CONSTRAINT field_defs_formula_shape_check CHECK (CASE
        WHEN kind <> 'formula' THEN formula IS NULL
        ELSE COALESCE(jsonb_typeof(formula) = 'object', false) AND NOT required
            AND cardinality(write_role_ids) = 0 AND cardinality(write_group_ids) = 0
    END);
