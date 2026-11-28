ALTER TABLE field_defs DROP CONSTRAINT field_defs_kind_check;
ALTER TABLE field_defs
    ADD COLUMN compound_children jsonb,
    ADD COLUMN compound_layout text,
    ADD CONSTRAINT field_defs_kind_check CHECK (kind IN ('text', 'number', 'select', 'boolean',
        'multi_select', 'date', 'date_range', 'percentage', 'url', 'member', 'multi_member',
        'rich_text', 'tags', 'attachment', 'compound')),
    ADD CONSTRAINT field_defs_compound_shape_check CHECK (CASE
        WHEN kind <> 'compound' THEN compound_children IS NULL AND compound_layout IS NULL
        WHEN jsonb_typeof(compound_children) = 'array' THEN jsonb_array_length(compound_children) BETWEEN 1 AND 16
            AND COALESCE(compound_layout IN ('list', 'form'), false)
        ELSE false
    END);
